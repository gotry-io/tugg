//go:build darwin && arm64

package machine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/vz"
)

const (
	leastProcessors = 2 // for macOS
	copyTime        = 20 * time.Minute
	setupTime       = 2 * time.Minute
	grace           = time.Minute // after the time limit, which the runner sees to
	tellEvery       = time.Second
	megabyte        = 1 << 20
)

var errStopped = errors.New("the attempt was to end")

// Run runs an attempt in a machine. How the step has ended is known when that is on the disk of this Mac.
func (m *machines) Run(id string, stop <-chan os.Signal, log *site.Logbook, begun func() error) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		select {
		case <-stop:
			cancel(errStopped)
		case <-ctx.Done():
		}
	}()
	runs := false
	err := m.run(ctx, id, log, func() error { runs = true; return begun() })
	switch {
	case err == nil:
	case runs && !errors.Is(err, errStopped):
		log.Say("The machine did not bring the step to its end: %v", err)
	case !runs && errors.Is(err, vz.ErrLimit):
		return site.Refusal{Kind: engine.ErrFull, Why: err.Error()}
	case !runs:
		return err
	}
	return nil
}

func (m *machines) run(ctx context.Context, id string, log *site.Logbook, begun func() error) error {
	if self, err := os.Executable(); err == nil {
		now := strings.TrimPrefix(filepath.Base(self), starter)
		m.Tidy(map[string]string{site.Helper: site.Helper + now, starter: starter + now})
	}
	a, err := m.Read(id)
	if err != nil {
		return err
	}
	places, all, err := m.places(a.Mounts)
	if err != nil {
		return err
	}
	step, err := runner.Read(places)
	if err != nil {
		return errors.Join(begun(), err)
	}
	damaged, err := runner.Damaged(places, step)
	if err != nil {
		return err
	}
	if len(damaged) > 0 {
		return errors.Join(begun(), runner.Claim(places), runner.Record(places, &runner.Ending{Damaged: damaged}))
	}
	system, err := m.find(a.Image)
	if err != nil {
		return err
	}
	has, err := m.attach(id, all)
	if err != nil {
		return err
	}
	var disks, sticks []string
	for _, c := range has {
		if name := filepath.Join(m.Attempt(id), caches, c.volume); c.fresh {
			sticks = append(sticks, name)
		} else {
			disks = append(disks, name)
		}
	}
	g, err := start(ctx, vz.Config{
		Files: vz.In(m.Attempt(id), m.system()), Processors: max(leastProcessors, len(a.Processors)), Memory: size(a.Memory.Limit),
		Disks: disks, Sticks: sticks, Shares: []vz.Share{{Tag: compilersTag, Dir: shared(system.Directory)}}, Throwaway: true,
	}, !a.Network, (*vz.Machine).Start)
	if err != nil {
		return err
	}
	defer g.cut()
	if err := begun(); err != nil {
		return err
	}
	if err := runner.Claim(places); err != nil {
		return err
	}
	c := runner.Confines{Places: guest.Places, Network: a.Network, Alone: &runner.Alone{
		User: guest.user, Memory: a.Memory.Limit + a.Memory.Swap,
	}}
	if c.Alone.Env, err = m.setUp(g, system, has, !a.Network); err != nil {
		return err
	}
	if err := m.step(g, id, places, step, a, c, log); err != nil {
		return err
	}
	return m.leave(g, id, has, log)
}

// size is the memory of a machine for a step.
func size(limit int64) int64 {
	return max(engine.LeastMacOSMemory, (limit+engine.MacOSMemory+megabyte-1)/megabyte*megabyte)
}

// attach copies the disks of the caches for an attempt, and makes those that are not there yet.
func (m *machines) attach(id string, all []cache) (has []place, err error) {
	dir := filepath.Join(m.Attempt(id), caches)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for _, c := range all {
		to := filepath.Join(dir, c.volume)
		err := macos.Clone(m.Volume(c.volume), to)
		fresh := errors.Is(err, os.ErrNotExist)
		if fresh {
			var fs unix.Statfs_t
			if err = unix.Statfs(m.Dir, &fs); err == nil { // it can never have more than the Mac
				err = vz.NewDisk(to, diskName(c.volume), int64(fs.Blocks)*int64(fs.Bsize))
			}
		}
		if err != nil {
			return nil, err
		}
		has = append(has, place{c, fresh})
	}
	return has, nil
}

// setUp makes a machine ready for a step, and returns the variables that its command finds.
func (m *machines) setUp(g *running, o offer, has []place, closed bool) (env []string, err error) {
	if err := g.enter(answerTime, m.system()); err != nil {
		return nil, err
	}
	said, err := g.root(setupTime, setupFor(o, has, closed))
	if err != nil {
		return nil, fmt.Errorf("preparing the machine: %w", err)
	}
	env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "SHELL=/bin/sh", "HOME=" + guest.home, "USER=" + guest.user, "LOGNAME=" + guest.user,
		"DEVELOPER_DIR=" + o.Directory,
	}
	var lost []error // then the step has not begun, and the next attempt finds an empty cache
	for line := range strings.Lines(said) {
		switch what, rest, _ := strings.Cut(strings.TrimSpace(line), " "); what {
		case "temporary":
			env = append(env, "TMPDIR="+rest)
		case "lost":
			disk, why, _ := strings.Cut(rest, " ")
			for _, c := range has {
				if diskName(c.volume) == disk {
					lost = append(lost, site.Erase(m.Volume(c.volume)), fmt.Errorf("the cache at %s cannot be read, so it was deleted: %s", c.at, cmp.Or(why, "it has no file system")))
				}
			}
		}
	}
	return env, errors.Join(lost...)
}

// enter connects with the key of a system.
func (r *running) enter(limit time.Duration, system string) error {
	text, err := os.ReadFile(filepath.Join(system, "key"))
	if err != nil {
		return err
	}
	key, err := ssh.ParsePrivateKey(text)
	if err != nil {
		return err
	}
	return r.connect(limit, ssh.PublicKeys(key))
}

// step sends the files into the machine, runs the command there, and fetches what the runner has recorded.
func (m *machines) step(g *running, id string, places runner.Places, step runner.Step, a site.Begun, c runner.Confines, log *site.Logbook) error {
	program := a.Command[0]
	if name, ok := strings.CutPrefix(program, runner.Inside.Store+"/"); ok && filepath.IsLocal(name) {
		program = filepath.Join(places.Store, name)
	}
	if err := g.put(setupTime, program, guest.program); err != nil {
		return fmt.Errorf("sending the runner into the machine: %w", err)
	}
	free, err := m.free()
	if err != nil {
		return err
	}
	c.Alone.Free = free
	with, err := confines(c)
	if err != nil {
		return err
	}
	does := func(what string) string { return "exec sudo -n " + guest.program + " " + what + " " + with }
	if err := g.talk(copyTime, does("receive"), func(conn io.ReadWriter) error {
		_, err := runner.Pass(places, step, conn)
		return err
	}); err != nil {
		return fmt.Errorf("sending the files into the machine: %w", err)
	}
	// From here on the step counts as started, also if the machine disappears.
	if err := runner.Note(places, runner.NetworkAlone(a.Network)); err != nil {
		return err
	}
	if err := g.talk(step.TimeLimit+grace, does("run"), func(conn io.ReadWriter) error {
		over := make(chan struct{})
		defer close(over)
		go m.tell(conn, over)
		return runner.ReadFrames(conn, func(kind byte, text []byte) error {
			if kind == runner.FrameUse {
				m.note(id, text)
			} else {
				log.Write(kind, text)
			}
			return nil
		})
	}); err != nil {
		return fmt.Errorf("the machine has not come to the end of the step: %w", err)
	}
	return g.talk(copyTime, does("send"), func(conn io.ReadWriter) error {
		ending, err := runner.Bring(places, conn)
		if err == nil && ending == nil {
			err = errors.New("the runner in the machine has recorded nothing")
		}
		return err
	})
}

func (m *machines) free() (int64, error) {
	var fs unix.Statfs_t
	err := unix.Statfs(m.Dir, &fs)
	return int64(fs.Bavail) * int64(fs.Bsize), err
}

// tell says to the runner again and again what it cannot know.
func (m *machines) tell(runs io.Writer, over <-chan struct{}) {
	for {
		if free, err := m.free(); err == nil {
			if _, err := io.WriteString(runs, runner.Word{Free: free, Time: time.Now().UnixNano()}.String()); err != nil {
				return
			}
		}
		select {
		case <-time.After(tellEvery):
		case <-over:
			return
		}
	}
}

// note keeps what the step uses, for whoever asks.
func (m *machines) note(id string, now []byte) {
	if !json.Valid(now) {
		return
	}
	to := filepath.Join(m.Attempt(id), useFile)
	if os.WriteFile(to+".new", now, 0o600) == nil {
		_ = os.Rename(to+".new", to)
	}
}

// leave shuts the machine down and gives its caches back. If it does not shut down, its disks are like after a
// power cut, and nothing of them is kept.
func (m *machines) leave(g *running, id string, has []place, log *site.Logbook) error {
	if !g.shut() {
		log.Say("The machine of the step did not shut down. What it has added to its caches is not kept.")
		return nil
	}
	dir := m.Attempt(id)
	for _, c := range has {
		from, to := filepath.Join(dir, caches, c.volume), m.Volume(c.volume)
		if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), toDisk(from), os.Rename(from, to)); err != nil {
			log.Say("The cache at %s could not be kept: %v", c.at, err)
		}
	}
	return errors.Join(toDisk(filepath.Join(dir, "disk")), os.WriteFile(filepath.Join(dir, whole), nil, 0o600))
}

// toDisk returns when what was written to a file is on the disk. While machines run, nothing waits for that.
func toDisk(name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// firstLaunch gives a system the parts that an Xcode installs. With the protection on, macOS lets no program from a
// shared directory install anything, so its own installer does it.
const firstLaunch = `xcodebuild -license accept
for one in "$(xcode-select -p)"/../Resources/Packages/*.pkg; do installer -pkg "$one" -target /; done
xcodebuild -runFirstLaunch
`

// first makes the disk for machines with an Xcode, if there is none yet. An Xcode installs parts of itself
// when it runs for the first time.
func (m *machines) first(o offer) error {
	to := m.base(o)
	if o.Version == "" || site.Exists(to) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	lock, err := macos.Take(to + ".lock")
	if err != nil {
		return err
	}
	defer lock.Unlock()
	if site.Exists(to) { // somebody else has just made it
		return nil
	}
	plain := o
	plain.Version = ""
	return site.Make(to, func(dir string) error {
		if err := copyDisks(m.base(plain), dir); err != nil {
			return err
		}
		g, err := start(context.Background(), vz.Config{
			Files: vz.In(dir, m.system()), Processors: leastProcessors, Memory: engine.LeastMacOSMemory,
			Shares: []vz.Share{{Tag: compilersTag, Dir: shared(o.Directory)}},
		}, false, (*vz.Machine).Start)
		if errors.Is(err, vz.ErrLimit) {
			return site.Refusal{Kind: engine.ErrFull, Why: err.Error()}
		}
		if err != nil {
			return err
		}
		defer g.cut()
		if err := g.enter(answerTime, m.system()); err != nil {
			return err
		}
		if _, err := g.root(copyTime, setupFor(o, nil, false)+firstLaunch); err != nil {
			return fmt.Errorf("the first launch of Xcode in a machine: %w", err)
		}
		if !g.shut() {
			return errors.New("the machine for the first launch of Xcode did not shut down")
		}
		return errors.Join(toDisk(filepath.Join(dir, "disk")), toDisk(filepath.Join(dir, "aux")))
	})
}
