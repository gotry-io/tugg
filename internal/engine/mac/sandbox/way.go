//go:build darwin && arm64

package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/runner"
)

var _ site.Way = (*accounts)(nil)

// Describe says what this Mac has.
func (s *accounts) Describe() (*engine.Machine, error) {
	m, err := site.Computer(s.own.Name)
	if err != nil {
		return nil, err
	}
	all, err := have()
	for _, one := range all {
		m.Images = append(m.Images, one.Image)
	}
	return m, err
}

func have() ([]site.Tools, error) {
	system, err := site.System()
	if err != nil {
		return nil, err
	}
	return site.Have(system)
}

func resolve(image string) (site.Tools, error) {
	all, err := have()
	if err != nil {
		return site.Tools{}, err
	}
	return site.Find(all, image)
}

// Resolve finds macOS, or an Xcode, by its version. Nothing is fetched.
func (s *accounts) Resolve(image string) (string, error) {
	found, err := resolve(image)
	return found.Image, err
}

// Program is this one.
func (s *accounts) Program() (string, error) { return os.Executable() }

// Env has what the short commands of tugg need.
func (s *accounts) Env() []string {
	return []string{"HOME=" + s.own.Home, "TMPDIR=" + s.own.Temporary[0]}
}

// Fill copies the home directory of the environment. One that only brings a program has none.
func (s *accounts) Fill(dir string, a site.Begun) error {
	from, to := s.Environment(a.From.Environment), filepath.Join(dir, home)
	fill := func() error { return macos.Clone(filepath.Join(from, home), to) }
	if a.From.Environment == "" || site.Exists(filepath.Join(from, site.Program)) {
		fill = func() error { return os.Mkdir(to, 0o755) }
	}
	if err := fill(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, memory), sum(a.Memory), 0o600)
}

// Base is nothing, because a home directory is empty before the first step.
func (s *accounts) Base(string) (string, error) { return "", nil }

// Keep copies what an attempt has left in the home directory.
func (s *accounts) Keep(id, to string) error {
	from := filepath.Join(s.Attempt(id), left)
	if !site.Exists(from) {
		return errors.New("what the attempt has left could not be kept; its log says why")
	}
	return macos.Clone(from, filepath.Join(to, home))
}

// Where is in the home directory for a cache that an attempt has.
func (s *accounts) Where(volume string) string {
	if now, _ := s.current(); now != nil && now.Installation == s.Installation {
		for _, m := range now.Mounts {
			if m.Volume == s.Volume(volume) {
				return m.At
			}
		}
	}
	return s.Volume(volume)
}

// Others are the caches at their places in the home directory, while an attempt goes on.
func (s *accounts) Others() (all []engine.Item, err error) {
	now, err := s.current()
	if now != nil && now.Installation == s.Installation {
		for _, m := range now.Mounts {
			all = append(all, engine.Item{Kind: engine.KindVolume, ID: filepath.Base(m.Volume)})
		}
	}
	return all, err
}

// Drop does nothing, because tugg brings no image here.
func (s *accounts) Drop(string) error { return nil }

// Idle says whether the account has nothing of this installation.
func (s *accounts) Idle() (bool, error) {
	now, err := s.current()
	return now == nil || now.Installation != s.Installation, err
}

// Places finds the directories that containers have at fixed places.
func (s *accounts) Places(mounts []engine.Mount) (runner.Places, error) {
	p, _, err := s.places(mounts)
	return p, err
}

// places also finds the caches.
func (s *accounts) places(mounts []engine.Mount) (p runner.Places, caches []mount, err error) {
	p.Work = s.own.Work()
	for _, m := range mounts {
		volume := s.Volume(m.Volume)
		switch m.Path {
		case runner.Inside.Store:
			p.Store = volume
		case runner.Inside.Attempt:
			p.Attempt = volume
		default:
			at, err := site.CachePlace(m.Path, p.Work, s.own.Home)
			if err != nil {
				return p, nil, err
			}
			if slices.ContainsFunc(caches, func(c mount) bool { return c.At == at }) {
				return p, nil, fmt.Errorf("%s is there already", m.Path)
			}
			caches = append(caches, mount{Volume: volume, At: at})
			continue
		}
		if err := os.MkdirAll(volume, 0o700); err != nil {
			return p, nil, err
		}
	}
	slices.SortFunc(caches, func(a, b mount) int { return cmp.Compare(a.At, b.At) }) // the outer ones first
	return p, caches, nil
}

// Settle does what the process of an attempt does at its end, if it had no time for that.
func (s *accounts) Settle(id string) error {
	for {
		now, err := s.current()
		if err != nil || now == nil || now.Installation != s.Installation || now.Attempt != id {
			return err
		}
		l, ok, err := macos.TakeNow(s.accountLock())
		if err != nil {
			return err
		}
		if ok {
			defer l.Unlock()
			return s.recover()
		}
		time.Sleep(10 * time.Millisecond) // another attempt does it just now, before it begins
	}
}

// Measure adds up what the processes of an attempt use.
func (s *accounts) Measure(id string) (*engine.Use, error) {
	now, err := s.current()
	if err != nil || now == nil || now.Installation != s.Installation || now.Attempt != id {
		return &engine.Use{}, err // it waits for the account, or has ended
	}
	use, err := s.own.Using(now.Group)
	if err != nil {
		return nil, err
	}
	return &engine.Use{Memory: use.Memory, Processor: use.Processor}, nil
}

func (s *accounts) memoryFile(id string) string { return filepath.Join(s.Attempt(id), memory) }

// sum is what the runner compares with. macOS decides by itself what it compresses, and counts that
// like the rest.
func sum(m engine.Memory) []byte { return strconv.AppendInt(nil, m.Limit+m.Swap, 10) }

// Limit tells the runner another limit.
func (s *accounts) Limit(id string, m engine.Memory) error {
	return site.Replace(s.memoryFile(id), sum(m))
}

// surroundings are the variables that a command finds, and nothing of what an SSH session has.
func surroundings(own *macos.Account, image string) ([]string, error) {
	all := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "SHELL=/bin/sh", "HOME=" + own.Home, "USER=" + own.Name, "LOGNAME=" + own.Name,
		"TMPDIR=" + own.Temporary[0] + string(os.PathSeparator),
	}
	if image == "" {
		return all, nil
	}
	tools, err := resolve(image)
	return append(all, "DEVELOPER_DIR="+tools.Directory), err
}
