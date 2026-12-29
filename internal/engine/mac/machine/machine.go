//go:build darwin && arm64

// Package machine is the way to run steps that change macOS: each has a virtual machine for itself, which is
// deleted after it (docs/design/macos-machines.md). It works under the account of the Mac's owner.
package machine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/vz"
)

// A site has besides:
//
//	system/                the systems from which machines start, which Prepare makes
//	starter-<checksum>     this program with the signature that macOS wants for starting machines
//	attempts/<name>/disk   and aux: the machine, a copy of those of a system or an environment
//	attempts/<name>/caches/<volume>
//	attempts/<name>/use    what the step uses at the moment
//	attempts/<name>/whole  is there if the machine has shut down properly
//
// A volume for a cache is a file with a disk.
type machines struct{ *site.Site }

var _ site.Way = (*machines)(nil)

const (
	starter = "starter-"
	caches  = "caches"
	useFile = "use"
	whole   = "whole"

	// SystemImage names the systems among the items of an engine.
	SystemImage = "system"
)

// Serve does one operation.
func Serve(installation, operation string, in io.Reader, out io.Writer) error {
	m, err := at(installation)
	if err != nil {
		return site.Refuse(out, err)
	}
	return m.Serve(operation, in, out)
}

func at(installation string) (*machines, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	m := &machines{&site.Site{Dir: filepath.Join(home, ".tugg", installation+site.Machines), Installation: installation}}
	m.Way = m
	return m, nil
}

// Describe says which systems there are, each with the compilers of this Mac.
func (m *machines) Describe() (*engine.Machine, error) {
	all, err := m.offers()
	if err != nil {
		return nil, err
	}
	about, err := site.Computer("machines")
	if err != nil {
		return nil, err
	}
	for _, one := range all {
		about.Images = append(about.Images, one.Image)
	}
	return about, nil
}

// An offer is an image of machines.
type offer struct {
	site.Tools
	original bool
}

const (
	ofMachine = ",machine" // at the end of the name of an image, which the sandbox does not have
	protected = "," + engine.Protected
)

// offers lists the images. Those that are for steps which do not ask for the system as Apple installs it come
// first.
func (m *machines) offers() (all []offer, err error) {
	have, err := m.about()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	compilers, err := site.Have(have.System)
	if err != nil {
		return nil, err
	}
	for _, original := range []bool{false, true} {
		if !original && !have.Small {
			continue
		}
		for _, one := range compilers {
			if one.Image += ofMachine; original {
				one.Image += protected
			}
			all = append(all, offer{one, original})
		}
	}
	return all, nil
}

func (m *machines) find(image string) (offer, error) {
	all, err := m.offers()
	if err != nil {
		return offer{}, err
	}
	if len(all) == 0 {
		return offer{}, site.Refusal{Kind: engine.ErrNoImage, Why: "no macOS for machines has been prepared on this Mac"}
	}
	compilers := make([]site.Tools, len(all))
	for i, one := range all {
		compilers[i] = one.Tools
	}
	found, err := site.Find(compilers, image)
	if err != nil {
		return offer{}, err
	}
	return all[slices.IndexFunc(all, func(o offer) bool { return o.Image == found.Image })], nil
}

// Resolve finds an image. Before the first machine with an Xcode starts, it is made ready for that.
func (m *machines) Resolve(image string) (string, error) {
	found, err := m.find(image)
	if err != nil {
		return "", err
	}
	return found.Image, m.first(found)
}

// guest are the directories of a machine.
var guest = struct {
	runner.Places
	top, home, user, program string
}{
	Places: runner.Places{Work: "/Users/tugg/work", Store: "/private/var/tugg/store", Attempt: "/private/var/tugg/attempt"},
	top:    "/private/var/tugg", home: "/Users/tugg", user: "tugg", program: "/private/var/tugg/runner",
}

// Places finds the directories on the Mac that a step in a container would see. A step in a machine has copies.
func (m *machines) Places(mounts []engine.Mount) (runner.Places, error) {
	p, _, err := m.places(mounts)
	return p, err
}

// A cache is a disk that a step finds at a place in its machine.
type cache struct{ volume, at string }

func (m *machines) places(mounts []engine.Mount) (p runner.Places, all []cache, err error) {
	for _, one := range mounts {
		switch one.Path {
		case runner.Inside.Store:
			p.Store = m.Volume(one.Volume)
		case runner.Inside.Attempt:
			p.Attempt = m.Volume(one.Volume)
		default:
			at, err := site.CachePlace(one.Path, guest.Work, guest.home)
			if err != nil {
				return p, nil, err
			}
			if slices.ContainsFunc(all, func(c cache) bool { return c.at == at }) {
				return p, nil, fmt.Errorf("%s is there already", one.Path)
			}
			all = append(all, cache{one.Volume, at})
		}
	}
	for _, dir := range []string{p.Store, p.Attempt} {
		if dir != "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return p, nil, err
			}
		}
	}
	slices.SortFunc(all, func(a, b cache) int { return strings.Compare(a.at, b.at) }) // the outer ones first
	return p, all, nil
}

// Program is this one with the signature that it needs. The Mac makes that itself, without a name.
func (m *machines) Program() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	signed := filepath.Join(m.Dir, m.starter(self))
	if site.Exists(signed) && exec.Command("/usr/bin/codesign", "--verify", signed).Run() == nil { // a power cut can damage it
		return signed, nil
	}
	return signed, sign(self, signed)
}

func (m *machines) starter(self string) string {
	return starter + strings.TrimPrefix(filepath.Base(self), site.Helper)
}

func sign(program, to string) error {
	dir, err := os.MkdirTemp(filepath.Dir(to), site.Unfinished)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	copied, wants := filepath.Join(dir, "program"), filepath.Join(dir, "entitlements")
	if err := errors.Join(macos.Clone(program, copied), os.WriteFile(wants, []byte(vz.Entitlements), 0o600)); err != nil {
		return err
	}
	if text, err := exec.Command("/usr/bin/codesign", "--sign", "-", "--force", "--entitlements", wants, copied).CombinedOutput(); err != nil {
		return fmt.Errorf("signing the program that starts machines: %w: %.500s", err, text)
	}
	return errors.Join(macos.Flush(copied), os.Rename(copied, to))
}

// Env has what the short commands of tugg need.
func (m *machines) Env() []string {
	return []string{"HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir()}
}

// Fill copies the disk of the environment or of the system. It takes no time and no space until something is
// written.
func (m *machines) Fill(dir string, a site.Begun) error {
	from := m.Environment(a.From.Environment)
	if a.From.Environment == "" {
		found, err := m.find(a.Image)
		if err != nil {
			return err
		}
		from = m.base(found)
	}
	return copyDisks(from, dir)
}

func copyDisks(from, to string) error {
	return errors.Join(macos.Clone(filepath.Join(from, "disk"), filepath.Join(to, "disk")), macos.Clone(filepath.Join(from, "aux"), filepath.Join(to, "aux")))
}

// Keep copies the disk of a machine that has shut down.
func (m *machines) Keep(id, to string) error {
	if !site.Exists(filepath.Join(m.Attempt(id), whole)) {
		return errors.New("the machine of the attempt has not shut down, so its disk cannot be kept")
	}
	return copyDisks(m.Attempt(id), to)
}

// Settle has nothing to do: without its process, a machine is gone.
func (m *machines) Settle(string) error { return nil }

// Measure says what the runner in the machine has seen last.
func (m *machines) Measure(id string) (*engine.Use, error) {
	by, err := macos.Holder(filepath.Join(m.Attempt(id), "lock"))
	if err != nil || by == 0 {
		return &engine.Use{}, err
	}
	var now runner.Now
	if err := site.IgnoreMissing(site.ReadJSON(filepath.Join(m.Attempt(id), useFile), &now)); err != nil {
		return nil, err
	}
	return &engine.Use{Memory: now.Memory, Processor: time.Duration(now.Processor)}, nil
}

// Limit is refused, because a machine has the memory with which it has started.
func (m *machines) Limit(string, engine.Memory) error {
	return errors.New("the memory of a machine with macOS does not change while it runs")
}

// Others are the systems, all as one image.
func (m *machines) Others() ([]engine.Item, error) {
	if !site.Exists(m.system()) {
		return nil, nil
	}
	return []engine.Item{{Kind: engine.KindImage, ID: SystemImage}}, nil
}

// Drop deletes the systems.
func (m *machines) Drop(image string) error {
	if image != SystemImage {
		return nil
	}
	return site.Erase(m.system())
}

// Idle says whether there are no systems.
func (m *machines) Idle() (bool, error) { return !site.Exists(m.system()), nil }

// system is the directory with the systems:
//
//	about      what they are, as JSON, and there only when all is complete
//	model, id  which Mac all machines are, since macOS on a disk belongs to one
//	key        for SSH; every machine knows it
//	original/  as Apple installs it
//	small/     without what no command needs
//	first/     copies of these in which an Xcode has run for the first time
func (m *machines) system() string { return filepath.Join(m.Dir, SystemImage) }

func (m *machines) at(parts ...string) string {
	return filepath.Join(append([]string{m.system()}, parts...)...)
}

// About is what is known of the systems.
type About struct {
	System string `json:"system"`        // the first part of the names of images
	Small  bool   `json:"small"`         // there is one without what no command needs
	Why    string `json:"why,omitempty"` // there is none
}

func (m *machines) about() (a About, err error) { return a, site.ReadJSON(m.at("about"), &a) }

// base is the directory of the disk from which machines with an image start.
func (m *machines) base(o offer) string {
	name := "small"
	if o.original {
		name = "original"
	}
	if o.Version == "" {
		return m.at(name)
	}
	return m.at("first", short(o.Name)+"-"+name)
}

func short(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// quoted is a word for a shell, whatever is in it.
func quoted(word string) string { return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'" }

func confines(c runner.Confines) (string, error) {
	b, err := json.Marshal(c)
	return quoted(string(b)), err
}
