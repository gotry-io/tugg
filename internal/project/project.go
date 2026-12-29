// Package project reads what a project says about itself: tugg.toml and its files
// (docs/design/project-file.md).
package project

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/pattern"
	"github.com/gotry-io/tugg/internal/runner"
)

// FileName is the project file.
const FileName = "tugg.toml"

// A Project is a directory with a project file, or a Git repository.
type Project struct {
	Root        string
	File        string      // the project file that counts, or nothing
	Unused      string      // the project's own one, if File is the user's
	In          string      // the name of the environment that Enter has chosen, if it has one
	Environment Environment // the usual one, until Enter chooses another
	On          []string    // labels that a worker needs, for commands that do not name their own
	Commands    map[string]Command

	others map[string]Environment
}

// Command returns the settings of a command, given as words.
func (p *Project) Command(words []string) Command {
	return p.Commands[strings.Join(strings.Fields(strings.Join(words, " ")), " ")]
}

// Enter chooses the environment with this name. Without a name, it is the one that the command always
// has, or the usual one.
func (p *Project) Enter(name string, command []string) error {
	if name == "" {
		name = p.Command(command).In
	}
	if name == "" {
		return nil
	}
	e, ok := p.others[name]
	if !ok {
		return p.without(name)
	}
	p.In, p.Environment = name, e
	return nil
}

func (p *Project) without(name string) error {
	if len(p.others) == 0 {
		return fmt.Errorf("the project has no environment %q; %s would describe it under [environments.%s]", name, FileName, name)
	}
	return fmt.Errorf("the project has no environment %q; it has: %s", name, strings.Join(slices.Sorted(maps.Keys(p.others)), ", "))
}

// An Environment is what a command finds besides the project's files.
type Environment struct {
	System  string    `toml:"system,omitempty"` // engine.Linux, also if it is empty, or engine.MacOS
	Image   string    `toml:"image,omitempty"`
	Xcode   string    `toml:"xcode,omitempty"`           // its version, or NewestXcode, on macOS
	Outside []string  `toml:"outside-sandbox,omitempty"` // programs that run without the sandbox, on macOS
	Caches  []string  `toml:"caches,omitempty"`          // below the project's directory, or elsewhere
	Shared  []string  `toml:"shared-caches,omitempty"`
	Install []Install `toml:"install,omitempty"`

	ChangesSystem bool `toml:"changes-system,omitempty"` // commands change macOS, so each gets one for itself
	Protected     bool `toml:"sip,omitempty"`            // and that one has System Integrity Protection

	Containers bool `toml:"containers,omitempty"` // commands start containers
}

// Known says whether the project names its environment, so that it need not be recognized.
func (e Environment) Known() bool { return e.Image != "" || e.OnMac() }

// OnMac says whether commands run on macOS.
func (e Environment) OnMac() bool { return e.System == engine.MacOS }

// Install is a command that adds to the environment.
type Install struct {
	Run   string   `toml:"run"`
	Files []string `toml:"files,omitempty"`
}

// A Command has settings that differ from the usual ones.
type Command struct {
	Run        string         `toml:"run"`
	In         string         `toml:"in"` // the environment it always has
	Inputs     []string       `toml:"inputs"`
	Outputs    []string       `toml:"outputs"`
	Memory     Size           `toml:"memory"`
	CPUs       int            `toml:"cpus"`
	Timeout    Duration       `toml:"timeout"`
	Network    *bool          `toml:"network"`
	Repeatable bool           `toml:"repeatable"`
	Git        *bool          `toml:"git"`
	On         []string       `toml:"on"`
	Step       map[string]any `toml:"step"`
}

// Size is a number of bytes, written like "6GB".
type Size int64

// UnmarshalText reads a size.
func (s *Size) UnmarshalText(b []byte) error {
	text := strings.ToUpper(strings.TrimSpace(string(b)))
	for unit, factor := range map[string]float64{"GB": 1 << 30, "MB": 1 << 20} {
		if number, ok := strings.CutSuffix(text, unit); ok {
			n, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
			if err != nil || n <= 0 || n > 1<<20 {
				break
			}
			*s = Size(n * factor)
			return nil
		}
	}
	return fmt.Errorf("%q is not a size like 6GB or 512MB", b)
}

// Duration is a time, written like "90s", "20m" or "2h".
type Duration time.Duration

// UnmarshalText reads a duration.
func (d *Duration) UnmarshalText(b []byte) error {
	t, err := time.ParseDuration(string(b))
	if err != nil || t <= 0 {
		return fmt.Errorf("%q is not a time like 90s, 20m or 2h", b)
	}
	*d = Duration(t)
	return nil
}

// Find looks for the project file in a directory and those above it. In the top directory of a Git repository,
// the one that only its user sees comes first. Without any, the project is the Git repository. Its environment
// has to be recognized if it does not name one.
func Find(dir string) (*Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for at := dir; ; at = filepath.Dir(at) {
		var there []string
		own, err := Local(at)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{own, filepath.Join(at, FileName)} {
			if _, err := os.Stat(name); err == nil {
				there = append(there, name)
			} else if name != "" && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		if len(there) > 0 {
			b, err := os.ReadFile(there[0])
			if err != nil {
				return nil, err
			}
			p, err := parse(b)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", there[0], err)
			}
			p.Root, p.File = at, there[0]
			if len(there) > 1 {
				p.Unused = there[1]
			}
			return p, nil
		}
		if at == filepath.Dir(at) {
			return top(dir)
		}
	}
}

// Local is where the user of a Git repository can have a project file that Git does not see, for its top
// directory. For any other directory it is empty.
func Local(dir string) (string, error) {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	out, err := (&Project{Root: dir}).git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.FromSlash(strings.TrimRight(out, "\n")), FileName), nil
}

func parse(b []byte) (*Project, error) {
	var file struct {
		On           []string               `toml:"on"`
		Environment  Environment            `toml:"environment"`
		Environments map[string]Environment `toml:"environments"`
		Command      map[string]Command     `toml:"command"`
	}
	known, err := toml.Decode(string(b), &file)
	if err != nil {
		return nil, err
	}
	for _, key := range known.Undecoded() {
		if len(key) > 2 && key[0] == "command" && key[2] == "step" {
			continue // refused below, with a better reason
		}
		return nil, fmt.Errorf("the key %s is not known", key)
	}
	p := &Project{Environment: file.Environment, On: file.On, Commands: file.Command, others: file.Environments}
	if err := p.Environment.settle(); err != nil {
		return nil, fmt.Errorf("[environment]: %w", err)
	}
	for name, e := range p.others {
		if !environmentName.MatchString(name) {
			return nil, fmt.Errorf("the name of the environment %q has to consist of small letters, digits and hyphens", name)
		}
		if err := e.settle(); err != nil {
			return nil, fmt.Errorf("[environments.%s]: %w", name, err)
		}
		p.others[name] = e
	}
	for name, c := range file.Command {
		if name != strings.Join(strings.Fields(name), " ") || name == "" {
			return nil, fmt.Errorf("the command %q has to be written with single spaces", name)
		}
		if err := errors.Join(patterns(c.Inputs), patterns(c.Outputs)); err != nil {
			return nil, fmt.Errorf("the command %q: %w", name, err)
		}
		if _, ok := p.others[c.In]; !ok && c.In != "" {
			return nil, fmt.Errorf("the command %q: %w", name, p.without(c.In))
		}
		if c.CPUs < 0 {
			return nil, fmt.Errorf("the command %q: cpus cannot be negative", name)
		}
		if len(c.Step) > 0 {
			return nil, fmt.Errorf("the command %q is described as steps, which this version of tugg cannot run", name)
		}
	}
	return p, nil
}

var environmentName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// settle checks an environment, and gives the caches below the project their full paths.
func (e *Environment) settle() error {
	if e.System != "" && e.System != engine.Linux && e.System != engine.MacOS {
		return fmt.Errorf("the system %q is not known; it is %q or %q", e.System, engine.Linux, engine.MacOS)
	}
	if !e.Known() && len(e.Install)+len(e.Caches)+len(e.Shared) > 0 {
		return errors.New("what it installs and keeps belongs to an image, so it needs one, such as image = \"python:3.13\"; tugg init shows the one that tugg would take")
	}
	outside := inContainer
	if e.OnMac() {
		outside = inHome
	}
	if err := e.settleMac(); err != nil {
		return err
	}
	for i, dir := range e.Caches {
		if !path.IsAbs(dir) && !strings.HasPrefix(dir, "~") {
			e.Caches[i] = path.Join(runner.Inside.Work, dir)
			if path.Clean(dir) != dir || !filepath.IsLocal(dir) || dir == "." {
				return fmt.Errorf("the cache %q has to be a directory below the project's", dir)
			}
		} else if err := outside(dir); err != nil {
			return err
		}
	}
	for _, dir := range e.Shared {
		if err := outside(dir); err != nil {
			return err
		}
		if slices.Contains(e.Caches, dir) {
			return fmt.Errorf("the cache %q is shared or not, and cannot be both", dir)
		}
	}
	for i, in := range e.Install {
		if strings.TrimSpace(in.Run) == "" {
			return fmt.Errorf("the install command %d is empty", i+1)
		}
		if err := patterns(in.Files); err != nil {
			return fmt.Errorf("the install command %d: %w", i+1, err)
		}
	}
	return nil
}

// NewestXcode stands for the newest version that a Mac has.
const NewestXcode = "newest"

var xcodeVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}$`)

// settleMac checks the keys that differ between the systems.
func (e *Environment) settleMac() error {
	switch {
	case !e.OnMac() && e.Xcode != "":
		return errors.New("xcode needs system = \"macos\"")
	case !e.OnMac() && len(e.Outside) > 0:
		return errors.New("outside-sandbox needs system = \"macos\"; a container has no sandbox inside")
	case !e.OnMac() && e.ChangesSystem:
		return errors.New("changes-system needs system = \"macos\"; a container is the command's own anyway")
	case e.Protected && !e.ChangesSystem:
		return errors.New("sip is about the macOS that a command gets with changes-system = true")
	case e.ChangesSystem && len(e.Outside) > 0:
		return errors.New("with changes-system = true there is no sandbox, so outside-sandbox has no meaning")
	case e.OnMac() && e.Containers:
		return errors.New("a command on macOS cannot start containers; containers = true needs an image, or an environment that tugg recognizes")
	case e.OnMac() && e.Image != "":
		return errors.New("with system = \"macos\", commands run on macOS, without an image. xcode = \"27.2\" names the version of Xcode that they need")
	case e.Xcode != "" && e.Xcode != NewestXcode && !xcodeVersion.MatchString(e.Xcode):
		return fmt.Errorf("%q is not a version of Xcode, such as 27.2, and not %q", e.Xcode, NewestXcode)
	}
	for _, program := range e.Outside {
		if !path.IsAbs(program) || path.Clean(program) != program || strings.ContainsAny(program, "\"\\\n") {
			return fmt.Errorf("%q in outside-sandbox has to be the full path of a program", program)
		}
	}
	return nil
}

func inHome(dir string) error {
	below, ok := strings.CutPrefix(dir, "~/")
	if first, _, _ := strings.Cut(below, "/"); !ok || path.Clean(below) != below || !filepath.IsLocal(below) || below == "." || first == ".tugg" || first == ".ssh" {
		return fmt.Errorf("on macOS, the cache %q has to be in the home directory, such as ~/Library/Caches/org.swift.swiftpm, or below the project's", dir)
	}
	return nil
}

func inContainer(dir string) error {
	if !path.IsAbs(dir) || path.Clean(dir) != dir || dir == "/" || strings.HasPrefix(dir+"/", runner.Inside.Work+"/") || strings.HasPrefix(dir, "/.tugg") {
		return fmt.Errorf("the cache %q has to be the full path of a directory in the container, or one below the project's", dir)
	}
	return nil
}

func patterns(all []string) error {
	for _, p := range all {
		if !pattern.Valid(p) {
			return fmt.Errorf("%q does not name files in the project", p)
		}
	}
	return nil
}

// Identity names the project. All worktrees of a repository have the same one, so that they share
// caches and what is known of commands.
func (p *Project) Identity() (string, error) {
	out, err := p.git("rev-parse", "--path-format=absolute", "--git-common-dir", "--show-prefix")
	repository, below, _ := strings.Cut(strings.TrimRight(out, "\n"), "\n")
	return repository + ":" + strings.TrimSuffix(below, "/"), err
}

func (p *Project) git(args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = p.Root
	var complaint bytes.Buffer
	c.Stderr = &complaint
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("asking Git about the project: %w: %s", err, strings.TrimSpace(complaint.String()))
	}
	return string(out), nil
}

// tracked is what Git writes before the name of a file that it tracks: mode, checksum, and stage.
// The mode of a submodule is 160000.
var tracked = regexp.MustCompile(`^([0-7]{6}) [0-9a-f]{40,64} [0-3]\t`)

// names lists what Git tracks below a directory of the project, and new files that it does not
// ignore, also in submodules.
func (p *Project) names(dir string) ([]string, error) {
	out, err := p.git("-C", filepath.Join(p.Root, filepath.FromSlash(dir)), "ls-files", "-z", "--stage", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range strings.SplitSeq(strings.TrimRight(out, "\x00"), "\x00") {
		entry := tracked.FindStringSubmatch(name)
		if entry != nil {
			name = name[len(entry[0]):]
		}
		full := path.Join(dir, name)
		if entry == nil || entry[1] != "160000" {
			names = append(names, full)
			continue
		}
		// In the empty directory of one that was not fetched, Git would list the repository around it.
		if _, err := os.Stat(filepath.Join(p.Root, filepath.FromSlash(full), ".git")); err == nil {
			below, err := p.names(full)
			if err != nil {
				return nil, err
			}
			names = append(names, below...)
		}
	}
	return names, nil
}

// Files lists the project's files with their checksums: those Git tracks and new ones it does
// not ignore, as they are on disk.
func (p *Project) Files() ([]runner.File, error) {
	names, err := p.names("")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	names = slices.Compact(names) // a file with a conflict is in the list more than once
	files := make([]runner.File, len(names))
	problems := make([]error, len(names))
	var workers sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		workers.Go(func() {
			for i := range next {
				files[i], problems[i] = p.look(names[i])
			}
		})
	}
	for i := range names {
		next <- i
	}
	close(next)
	workers.Wait()
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	// What Git tracks and is deleted, and other repositories inside this one, have no contents.
	return slices.DeleteFunc(files, func(f runner.File) bool { return f.Path == "" }), nil
}

func (p *Project) look(name string) (runner.File, error) {
	full := filepath.Join(p.Root, filepath.FromSlash(name))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) || name == "" {
		return runner.File{}, nil
	}
	if err != nil {
		return runner.File{}, err
	}
	switch {
	case info.IsDir():
		return runner.File{}, nil
	case info.Mode()&fs.ModeSymlink != 0:
		to, err := os.Readlink(full)
		return runner.File{Path: name, Link: to}, err
	case !info.Mode().IsRegular():
		return runner.File{}, fmt.Errorf("%s is not a file", name)
	}
	f, err := os.Open(full)
	if err != nil {
		return runner.File{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return runner.File{Path: name, Sum: hex.EncodeToString(h.Sum(nil)), Size: n, Exec: info.Mode()&0o100 != 0}, err
}

// Select returns the files that fit one of the patterns. A pattern that nothing fits is an
// error: it is a typing mistake, or a file that Git ignores.
func Select(files []runner.File, patterns []string) ([]runner.File, error) {
	used := make([]bool, len(patterns))
	var all []runner.File
	for _, f := range files {
		fits := false
		for i, p := range patterns {
			if pattern.Match(p, f.Path) {
				used[i], fits = true, true
			}
		}
		if fits {
			all = append(all, f)
		}
	}
	if i := slices.Index(used, false); i >= 0 {
		return nil, fmt.Errorf("no file of the project fits %q; files that Git ignores do not count", patterns[i])
	}
	return all, nil
}
