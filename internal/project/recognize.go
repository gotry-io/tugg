package project

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/runner"
)

// This file finds out which environment a project needs from the files it has for its tools
// (docs/design/recognition.md).

// severalLanguages is the image on which more than one language is installed.
const severalLanguages = "ghcr.io/jdx/mise:2026.10.4-debian"

// usual versions are those for a project that names none.
var usual = map[string]version{"Go": {1}, "Node.js": {24}, "Python": {3, 13}, "Rust": {1}}

// elsewhere are directories whose files are about something else than the project.
var elsewhere = []string{"examples", "fixtures", "node_modules", "testdata", "third_party", "vendor"}

// unknownLocks are lock files that would have to be installed, and that tugg does not know.
var unknownLocks = []string{"bun.lock", "bun.lockb", "Pipfile.lock", "pdm.lock"}

const wayOut = ". Make that clear there, or name an image and what is installed on it in a tugg.toml"

// A found is an environment as a tugg.toml would describe it, and what it says about itself.
type found struct {
	Environment
	said string
}

// sandboxOf is what SwiftPM and Xcode open a sandbox with. There is none inside another one.
const sandboxOf = "/usr/bin/sandbox-exec"

// A language is one that the project uses.
type language struct {
	name    string
	version version
	from    string // the file that says so
	named   bool   // whether that names a version
}

func (l language) String() string {
	switch {
	case l.name == "Swift" && l.named:
		return fmt.Sprintf("Xcode %s (%s)", l.version, l.from)
	case l.name == "Swift":
		return fmt.Sprintf("the newest Xcode (%s names no version)", l.from)
	case l.named:
		return fmt.Sprintf("%s %s (%s)", l.name, l.version, l.from)
	case len(l.version) == 1 && l.name != "Node.js":
		return fmt.Sprintf("the latest %s (%s names no version)", l.name, l.from)
	}
	return fmt.Sprintf("%s (%s names no version, so %s)", l.name, l.from, l.version)
}

// A recognizer looks at the files of one project.
type recognizer struct {
	root      string
	files     []runner.File
	names     []string            // of the files that count, those nearest to the top first
	by        map[string][]string // the same, by the last part of the name
	languages []language
	env       Environment
	missing   []string // languages of which nothing is installed
}

// Recognize gives the project the environment that its files ask for, and says what that is.
func (p *Project) Recognize(files []runner.File) (string, error) {
	f, err := recognize(p.Root, files)
	if err != nil {
		return "", err
	}
	f.Containers = p.Environment.Containers // which nobody can see in the files
	p.Environment = f.Environment
	return f.said, p.Environment.settle()
}

// Describe writes the environment that the project's files ask for as a tugg.toml.
func Describe(root string, files []runner.File) (text []byte, said string, err error) {
	f, err := recognize(root, files)
	if err != nil {
		return nil, "", err
	}
	var b bytes.Buffer
	to := toml.NewEncoder(&b)
	to.Indent = ""
	err = to.Encode(struct {
		Environment Environment `toml:"environment"`
	}{f.Environment})
	return b.Bytes(), f.said, err
}

func recognize(root string, files []runner.File) (found, error) {
	r := &recognizer{root: root, files: files, by: map[string][]string{}}
	for _, f := range files {
		parts := strings.Split(f.Path, "/")
		if f.Link == "" && !slices.ContainsFunc(parts[:len(parts)-1], func(dir string) bool { return slices.Contains(elsewhere, dir) }) {
			r.names = append(r.names, f.Path)
		}
	}
	slices.SortStableFunc(r.names, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")), cmp.Compare(a, b))
	})
	for _, name := range r.names {
		r.by[path.Base(name)] = append(r.by[path.Base(name)], name)
	}
	for _, look := range []func() error{r.refuse, r.golang, r.node, r.python, r.rust, r.swift} {
		if err := look(); err != nil {
			return found{}, err
		}
	}
	if len(r.languages) == 0 {
		return found{}, errors.New("there is no tugg.toml that names an image, and none of the project's files says which language it uses. Write a tugg.toml, for example:\n\n[environment]\nimage = \"debian:13\"")
	}
	r.image()
	if err := r.dependencies(); err != nil {
		return found{}, err
	}
	return found{r.env, r.say()}, nil
}

func (r *recognizer) say() string {
	var all []string
	for _, l := range r.languages {
		all = append(all, l.String())
	}
	text := "The project's files ask for " + strings.Join(all, ", ") + "."
	if len(r.missing) > 0 {
		text += " Without a lock file, nothing is installed for " + strings.Join(r.missing, " and ") + "."
	}
	if len(r.env.Outside) > 0 {
		text += " " + strings.Join(r.env.Outside, " and ") + ", which Swift needs, may run outside tugg's sandbox."
	}
	return text
}

func (r *recognizer) read(name string) ([]byte, error) {
	f, err := os.Open(filepath.Join(r.root, filepath.FromSlash(name)))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const most = 64 << 20 // lock files are the largest
	b, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && len(b) > most {
		err = fmt.Errorf("%s is too large", name)
	}
	return b, err
}

func unclear(format string, a ...any) error {
	return fmt.Errorf("which environment the project needs is not clear: "+format+wayOut, a...)
}

func (r *recognizer) refuse() error {
	for _, name := range r.names {
		if slices.Contains(unknownLocks, path.Base(name)) {
			return unclear("tugg does not know how to install %s", name)
		}
	}
	return nil
}

var goVersion = regexp.MustCompile(`(?m)^(?:go[ \t]+|toolchain[ \t]+go)(\S+)`)

// golang takes the highest version, since each file names the lowest that will do.
func (r *recognizer) golang() error {
	mods := r.by["go.mod"]
	if len(mods) == 0 {
		return nil
	}
	l := language{name: "Go", version: usual["Go"], from: mods[0]}
	if pinned, err := r.fromFiles("Go"); err != nil {
		return err
	} else if pinned != nil {
		l = *pinned
	}
	for _, name := range slices.Concat(mods, r.by["go.work"]) {
		text, err := r.read(name)
		if err != nil {
			return err
		}
		for _, m := range goVersion.FindAllSubmatch(text, -1) {
			v, ok := parseVersion(string(m[1]))
			if !ok {
				return unclear("%s names the version %s of Go", name, m[1])
			}
			if v.compare(l.version) > 0 {
				l.version, l.from, l.named = v, name, true
			}
		}
	}
	r.languages = append(r.languages, l)
	return nil
}

func (r *recognizer) node() error {
	packages := r.by["package.json"]
	if len(packages) == 0 {
		return nil
	}
	l, err := r.fromFiles("Node.js", ".nvmrc", ".node-version")
	if err != nil {
		return err
	}
	if l == nil {
		var all []demand
		for _, name := range packages {
			var one struct {
				Engines map[string]any `json:"engines"` // some write a list, which npm ignores
			}
			text, err := r.read(name)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(text, &one); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
				return fmt.Errorf("%s: %w", name, err)
			}
			if text, ok := one.Engines["node"].(string); ok {
				all = append(all, demand{name, text})
			}
		}
		if l, err = choose("Node.js", packages[0], all, parseNodeRange); err != nil {
			return err
		}
	}
	r.languages = append(r.languages, *l)
	return nil
}

func (r *recognizer) python() error {
	projects, required := r.by["pyproject.toml"], r.by["requirements.txt"]
	if len(projects)+len(required) == 0 {
		return nil
	}
	l, err := r.fromFiles("Python", ".python-version")
	if err != nil {
		return err
	}
	if l == nil {
		var all []demand
		for _, name := range projects {
			one, err := r.pyproject(name)
			if err != nil {
				return err
			}
			for _, text := range []any{one.Project.Python, one.Tool.Poetry.Dependencies["python"]} {
				if text, ok := text.(string); ok && text != "" {
					all = append(all, demand{name, text})
				}
			}
		}
		if l, err = choose("Python", slices.Concat(projects, required)[0], all, parsePythonRange); err != nil {
			return err
		}
	}
	r.languages = append(r.languages, *l)
	return nil
}

type pyproject struct {
	Project struct {
		Python string `toml:"requires-python"`
	} `toml:"project"`
	Tool struct {
		UV struct {
			Version string `toml:"required-version"`
		} `toml:"uv"`
		Poetry struct {
			Dependencies map[string]any `toml:"dependencies"`
		} `toml:"poetry"`
	} `toml:"tool"`
}

func (r *recognizer) pyproject(name string) (one pyproject, err error) {
	text, err := r.read(name)
	if err != nil {
		return one, err
	}
	if err := toml.Unmarshal(text, &one); err != nil {
		return one, fmt.Errorf("%s: %w", name, err)
	}
	return one, nil
}

func (r *recognizer) rust() error {
	manifests := r.by["Cargo.toml"]
	if len(manifests) == 0 {
		return nil
	}
	l := language{name: "Rust", version: usual["Rust"], from: manifests[0]}
	if name, ok := r.toolchain(); ok {
		text, err := r.read(name)
		if err != nil {
			return err
		}
		var file struct {
			Toolchain struct {
				Channel string `toml:"channel"`
			} `toml:"toolchain"`
		}
		channel := strings.TrimSpace(string(text)) // the old form has only that
		if _, err := toml.Decode(string(text), &file); err == nil {
			channel = file.Toolchain.Channel
		} else if path.Base(name) == "rust-toolchain.toml" || strings.Contains(channel, "\n") {
			return fmt.Errorf("%s: %w", name, err)
		}
		l.from, l.named = name, true
		// rustup installs any other channel, such as nightly, on top of the usual version.
		if v, ok := parseVersion(channel); ok {
			l.version = v
		}
	} else if pinned, err := r.fromFiles("Rust"); err != nil {
		return err
	} else if pinned != nil {
		l = *pinned
	}
	r.languages = append(r.languages, l)
	return nil
}

// swift is what a project uses that has no other language. One that has gets an image for that, and what is in
// Swift needs a second environment, on a Mac.
func (r *recognizer) swift() error {
	from := slices.Concat(r.by["Package.swift"], r.by["project.pbxproj"])
	if len(from) == 0 || len(r.languages) > 0 {
		return nil
	}
	l, err := r.fromFiles("Swift", ".xcode-version")
	if err != nil {
		return err
	}
	if l == nil {
		l = &language{name: "Swift", from: from[0]}
	}
	r.languages = append(r.languages, *l)
	return nil
}

// toolchain is the file that rustup reads in the top directory of the Rust code, or above it.
func (r *recognizer) toolchain() (string, bool) {
	for dir := path.Dir(r.by["Cargo.toml"][0]); ; dir = path.Dir(dir) {
		for _, base := range []string{"rust-toolchain.toml", "rust-toolchain"} {
			if name := path.Join(dir, base); slices.Contains(r.by[base], name) {
				return name, true
			}
		}
		if dir == "." {
			return "", false
		}
	}
}

// fromFiles reads the files that name versions: those that contain one and nothing else, and those
// of mise and asdf. It returns nil if none names this language.
func (r *recognizer) fromFiles(name string, bases ...string) (*language, error) {
	var all []demand
	for _, base := range bases {
		for _, file := range r.by[base] {
			text, err := r.read(file)
			if err != nil {
				return nil, err
			}
			all = append(all, demand{file, firstLine(text)})
		}
	}
	tools, err := r.tools(name)
	if err != nil {
		return nil, err
	}
	var l *language
	for _, d := range append(all, tools...) {
		v, ok := parseVersion(strings.TrimPrefix(d.text, "v"))
		if slices.Contains([]string{"lts/*", "lts", "latest", "stable"}, d.text) {
			v, ok = usual[name]
		}
		switch {
		case !ok:
			return nil, unclear("%s names the version %q of %s", d.file, d.text, name)
		case l == nil:
			l = &language{name, v, d.file, true}
		case !v.equal(l.version):
			return nil, unclear("%s names %s %s, and %s names %s", l.from, name, l.version, d.file, v)
		}
	}
	return l, nil
}

// tools finds a language in the files of mise and asdf, which list tools of all kinds.
func (r *recognizer) tools(language string) (all []demand, err error) {
	names := map[string][]string{"Go": {"go", "golang"}, "Node.js": {"node", "nodejs"}, "Python": {"python"}, "Rust": {"rust"}}[language]
	for _, file := range r.by[".tool-versions"] {
		text, err := r.read(file)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(text)) {
			line, _, _ = strings.Cut(line, "#")
			if words := strings.Fields(line); len(words) > 1 && slices.Contains(names, words[0]) {
				all = append(all, demand{file, words[1]})
			}
		}
	}
	for _, file := range slices.Concat(r.by["mise.toml"], r.by[".mise.toml"]) {
		text, err := r.read(file)
		if err != nil {
			return nil, err
		}
		var one struct {
			Tools map[string]any `toml:"tools"`
		}
		if err := toml.Unmarshal(text, &one); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, name := range names {
			if what, ok := one.Tools[name]; ok {
				if table, ok := what.(map[string]any); ok {
					what = table["version"]
				}
				all = append(all, demand{file, fmt.Sprint(what)}) // a list is not a version, and is refused as one
			}
		}
	}
	return all, nil
}

func firstLine(text []byte) string {
	for lines := bufio.NewScanner(bytes.NewReader(text)); lines.Scan(); {
		if line, _, _ := strings.Cut(lines.Text(), "#"); strings.TrimSpace(line) != "" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// image names the image, and what makes it one for these languages.
func (r *recognizer) image() {
	official := map[string]string{"Go": "golang", "Node.js": "node", "Python": "python", "Rust": "rust"}
	if l := r.uses("Swift"); l != nil {
		r.env.System, r.env.Xcode, r.env.Outside = engine.MacOS, NewestXcode, []string{sandboxOf}
		if l.named {
			r.env.Xcode = l.version.String()
		}
		return
	}
	if len(r.languages) == 1 {
		l := r.languages[0]
		r.env.Image = official[l.name] + ":" + l.version.String()
		return
	}
	r.env.Image = severalLanguages
	run := "apt-get update -q && apt-get install -qy --no-install-recommends build-essential pkg-config python3"
	var tools []string
	for _, l := range r.languages {
		if name, ok := map[string]string{"Go": "go", "Node.js": "node", "Python": "python"}[l.name]; ok {
			tools = append(tools, name+"@"+l.version.String())
		}
	}
	if len(tools) > 0 {
		// What the project says to mise is about other tools too, which are not here.
		run += ` && mkdir -p /etc/mise && echo 'ignored_config_paths = ["` + runner.Inside.Work + `"]' > /etc/mise/miserc.toml && mise use --global --yes ` + strings.Join(tools, " ")
	}
	r.install(run)
	if l := r.uses("Rust"); l != nil {
		version := l.version.String()
		if version == usual["Rust"].String() {
			version = "stable"
		}
		// The names in cargo/bin all are rustup, which looks at the name it is called by.
		r.install("curl -fsSL https://sh.rustup.rs | sh -s -- -y --no-modify-path --profile minimal --component clippy,rustfmt --default-toolchain " + version +
			" && ln -s /root/.cargo/bin/* /usr/local/bin/")
	}
}

func (r *recognizer) uses(name string) *language {
	if i := slices.IndexFunc(r.languages, func(l language) bool { return l.name == name }); i >= 0 {
		return &r.languages[i]
	}
	return nil
}

func (r *recognizer) install(run string, files ...string) {
	for i, name := range files {
		files[i] = literal(name)
	}
	r.env.Install = append(r.env.Install, Install{Run: run, Files: files})
}

// literal is the pattern that fits this name only.
func literal(name string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(name)
}

// in is a command in a directory of the project.
func in(dir, run string) string {
	if dir == "." {
		return run
	}
	if strings.Trim(dir, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-") != "" {
		dir = "'" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
	}
	return "cd " + dir + " && " + run
}

func (r *recognizer) dependencies() error {
	if r.uses("Go") != nil {
		modules := "/go/pkg/mod" // where the official image has them
		if r.env.Image == severalLanguages {
			modules = "/root/go/pkg/mod"
		}
		r.env.Shared = append(r.env.Shared, modules, "/root/.cache/go-build")
	}
	for _, one := range []struct {
		language string
		install  func() (bool, error)
	}{{"Node.js", r.nodePackages}, {"Python", r.pythonPackages}} {
		if r.uses(one.language) == nil {
			continue
		}
		some, err := one.install()
		if err != nil {
			return err
		}
		if !some {
			r.missing = append(r.missing, one.language)
		}
	}
	if r.uses("Rust") != nil {
		home := "/usr/local/cargo" // where the official image has it
		if r.env.Image == severalLanguages {
			home = "/root/.cargo"
		}
		r.env.Shared = append(r.env.Shared, home+"/registry", home+"/git")
		if name, ok := r.toolchain(); ok {
			r.install(in(path.Dir(name), "rustup toolchain install --no-self-update"), name)
		}
		for _, name := range r.by["Cargo.lock"] {
			r.env.Caches = append(r.env.Caches, path.Join(path.Dir(name), "target"))
		}
	}
	if r.uses("Swift") != nil {
		r.swiftPackages()
	}
	return nil
}

// swiftPackages has SwiftPM fetch what each lock file beside a Package.swift names.
func (r *recognizer) swiftPackages() {
	r.env.Shared = append(r.env.Shared, "~/Library/Caches/org.swift.swiftpm")
	var manifests []string // which name each other by their directories, wherever those are
	for _, f := range r.files {
		if base := path.Base(f.Path); base == "Package.swift" || strings.HasPrefix(base, "Package@swift-") && path.Ext(base) == ".swift" {
			manifests = append(manifests, f.Path)
		}
	}
	slices.Sort(manifests)
	for _, lock := range r.by["Package.resolved"] {
		if len(r.beside(lock, "Package.swift")) > 0 {
			r.install(in(path.Dir(lock), "swift package resolve --force-resolved-versions"), append([]string{lock}, manifests...)...)
		}
	}
}

// beside are the files of these names that are next to another one.
func (r *recognizer) beside(name string, bases ...string) []string {
	var all []string
	for _, base := range bases {
		if one := path.Join(path.Dir(name), base); slices.Contains(r.by[base], one) {
			all = append(all, one)
		}
	}
	return all
}

func (r *recognizer) nodePackages() (some bool, err error) {
	type manager struct{ lock, cache string }
	managers := []manager{{"package-lock.json", "/root/.npm"}, {"pnpm-lock.yaml", "/root/.local/share/pnpm/store"}, {"yarn.lock", "/usr/local/share/.cache/yarn"}}
	var locks []string
	for _, m := range managers {
		locks = append(locks, r.by[m.lock]...)
	}
	pnpm := ""
	for _, m := range managers {
		for _, lock := range r.by[m.lock] {
			if len(r.beside(lock, "package-lock.json", "pnpm-lock.yaml", "yarn.lock")) > 1 {
				return false, unclear("there is more than one lock file beside %s", lock)
			}
			files := append([]string{lock}, r.beside(lock, ".npmrc", "pnpm-workspace.yaml", ".yarnrc")...)
			members, err := r.members(lock, locks)
			if err != nil {
				return false, err
			}
			files = append(files, members...)
			var run string
			switch m.lock {
			case "package-lock.json":
				run = "npm ci"
			case "yarn.lock":
				text, err := r.read(lock)
				if err != nil {
					return false, err
				}
				if !bytes.Contains(text, []byte("# yarn lockfile v1")) {
					return false, unclear("%s is of a Yarn that tugg does not know how to install", lock)
				}
				run = "yarn install --frozen-lockfile"
				if r.env.Image == severalLanguages {
					run = "npm install --global yarn && " + run
				}
			case "pnpm-lock.yaml":
				version, err := r.pnpm(lock)
				if err != nil {
					return false, err
				}
				if pnpm != "" && pnpm != version {
					return false, unclear("the project uses pnpm %s and %s", pnpm, version)
				}
				if pnpm == "" {
					r.install("npm install --global pnpm@" + version)
				}
				pnpm, run = version, "pnpm install --frozen-lockfile"
			}
			r.install(in(path.Dir(lock), run), files...)
			some = true
		}
		if len(r.by[m.lock]) > 0 {
			r.env.Shared = append(r.env.Shared, m.cache)
		}
	}
	return some, nil
}

// members are the package.json files that a lock file is about: those below it that are not
// nearer to another one, and the files that their scripts name. Patches belong to the packages
// they change.
func (r *recognizer) members(lock string, locks []string) ([]string, error) {
	top := path.Dir(lock)
	var all []string
	for _, name := range r.names {
		if path.Base(name) != "package.json" && !below(name, path.Join(top, "patches")) {
			continue
		}
		nearest := ""
		for _, l := range locks {
			if dir := path.Dir(l); below(name, dir) && (nearest == "" || len(dir) > len(nearest) || nearest == ".") {
				nearest = dir
			}
		}
		if nearest != top {
			continue
		}
		all = append(all, name)
		if path.Base(name) == "package.json" {
			named, err := r.scripts(name)
			if err != nil {
				return nil, err
			}
			all = append(all, named...)
		}
	}
	slices.Sort(all)
	return slices.Compact(all), nil
}

// scripts are the files of the project that the commands name which run after installing.
func (r *recognizer) scripts(name string) (all []string, err error) {
	var one struct {
		Scripts map[string]any `json:"scripts"`
	}
	text, err := r.read(name)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(text, &one); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	for _, when := range []string{"preinstall", "install", "postinstall", "prepare"} {
		command, _ := one.Scripts[when].(string)
		for _, word := range strings.FieldsFunc(command, func(c rune) bool { return strings.ContainsRune(" \t\"';&|()", c) }) {
			if file := path.Join(path.Dir(name), word); slices.Contains(r.by[path.Base(file)], file) {
				all = append(all, file)
			}
		}
	}
	return all, nil
}

func below(name, dir string) bool { return dir == "." || strings.HasPrefix(name, dir+"/") }

var exact = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.+-]*)?$`)

// pnpm is the version that the project names.
func (r *recognizer) pnpm(lock string) (string, error) {
	for _, name := range r.beside(lock, "package.json") {
		var one struct {
			Manager string `json:"packageManager"`
		}
		text, err := r.read(name)
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(text, &one); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		if version, ok := strings.CutPrefix(one.Manager, "pnpm@"); ok {
			version, _, _ = strings.Cut(version, "+") // a checksum
			if !exact.MatchString(version) {
				return "", unclear("%s names the version %q of pnpm", name, version)
			}
			return version, nil
		}
	}
	return "10", nil
}

// pip installs a tool. mise has to be told that there is a new one, and npm does that itself.
func (r *recognizer) pip(tool string) {
	run := "pip install " + tool
	if r.env.Image == severalLanguages {
		run += " && mise reshim"
	}
	r.install(run)
}

func (r *recognizer) pythonPackages() (bool, error) {
	uv, poetry := "", false
	for _, lock := range r.by["uv.lock"] {
		version := ""
		for _, name := range r.beside(lock, "pyproject.toml") {
			one, err := r.pyproject(name)
			if err != nil {
				return false, err
			}
			version = strings.TrimPrefix(one.Tool.UV.Version, "==")
			if !exact.MatchString(version) {
				version = "" // the latest is in the range, or uv says that it is not
			}
		}
		tool := "uv"
		if version != "" {
			tool += "==" + version
		}
		if uv != "" && uv != tool {
			return false, unclear("the project uses %s and %s", uv, tool)
		}
		if uv == "" {
			r.pip(tool)
			r.env.Shared = append(r.env.Shared, "/root/.cache/uv")
		}
		uv = tool
		r.install(in(path.Dir(lock), "uv sync --frozen --no-install-workspace"), append([]string{lock}, r.beside(lock, "pyproject.toml", ".python-version", "uv.toml")...)...)
		r.env.Caches = append(r.env.Caches, path.Join(path.Dir(lock), ".mypy_cache"))
	}
	for _, lock := range r.by["poetry.lock"] {
		if !poetry {
			r.pip("poetry")
			r.env.Shared = append(r.env.Shared, "/root/.cache/pypoetry/artifacts", "/root/.cache/pypoetry/cache")
			poetry = true
		}
		r.install(in(path.Dir(lock), "poetry install --no-root --no-interaction"), append([]string{lock}, r.beside(lock, "pyproject.toml", "poetry.toml")...)...)
		r.env.Caches = append(r.env.Caches, path.Join(path.Dir(lock), ".mypy_cache"))
	}
	if uv != "" || poetry {
		return true, nil
	}
	required := r.by["requirements.txt"]
	if len(required) == 0 {
		return false, nil
	}
	if len(required) > 1 && strings.Count(required[0], "/") == strings.Count(required[1], "/") {
		return false, unclear("%s and %s are for different environments", required[0], required[1])
	}
	dir := path.Dir(required[0])
	run := "pip install"
	for _, name := range r.beside(required[0], "requirements.txt", "requirements-dev.txt", "requirements-test.txt") {
		run += " -r " + path.Base(name)
	}
	var files []string
	for _, name := range r.names { // they can name each other
		base := path.Base(name)
		if path.Dir(name) == dir && path.Ext(base) == ".txt" && (strings.HasPrefix(base, "requirements") || strings.HasPrefix(base, "constraints")) {
			files = append(files, name)
		}
	}
	r.install(in(dir, run), files...)
	r.env.Shared = append(r.env.Shared, "/root/.cache/pip")
	r.env.Caches = append(r.env.Caches, path.Join(dir, ".mypy_cache"))
	return true, nil
}

// top is the project that a directory without a tugg.toml belongs to: its Git repository.
func top(dir string) (*Project, error) {
	p := &Project{Root: dir}
	out, err := p.git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("there is no %s in %s or above it, and it is not in a Git repository: %w", FileName, dir, err)
	}
	p.Root = filepath.FromSlash(strings.TrimRight(out, "\n"))
	return p, nil
}

// Write makes a new project file. One that exists stays as it is.
func Write(root string, text []byte) error {
	name := filepath.Join(root, FileName)
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s exists already", name)
	}
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	return errors.Join(err, f.Close())
}
