//go:build darwin && arm64

// Package sandbox is the way to run steps directly on a Mac: under an account that belongs to tugg, in the
// system's sandbox (docs/design/macos.md).
package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/runner"
)

// A site keeps in an attempt also:
//
//	home      its copy of the environment, until it begins
//	memory    how many bytes its processes can use, which the runner reads again and again
//	left      the home directory as the step left it
//
// and in an environment, home is what installing left in the home directory. The account and its home directory
// belong to one attempt at a time, whichever installation it is of: the one in the file "current", for which
// its process holds "account.lock".
type accounts struct {
	*site.Site
	own *macos.Account
}

const (
	home   = "home"
	memory = "memory"
	left   = "left"
)

// Serve does one operation under an account of tugg's.
func Serve(installation, operation string, in io.Reader, out io.Writer) error {
	// Whatever else happens, nothing is done under the account of a person.
	own, err := macos.Own()
	if err != nil {
		return site.Refuse(out, err)
	}
	return at(own, installation).Serve(operation, in, out)
}

func at(own *macos.Account, installation string) *accounts {
	s := &accounts{&site.Site{Dir: filepath.Join(own.Place(), installation), Installation: installation}, own}
	s.Way = s
	return s
}

// A mount is a cache that is in the home directory while an attempt goes on. It is moved there and
// back, so its files have their usual places, and nothing is copied.
type mount struct{ Volume, At string }

// A session is the attempt that has the account.
type session struct {
	Installation string
	Attempt      string
	Group        macos.Group // of its processes
	Mounts       []mount
}

const courtesy = 10 // how far a step stands behind the owner's programs

func (s *accounts) accountLock() string { return filepath.Join(s.own.Place(), "account.lock") }
func (s *accounts) currentFile() string { return filepath.Join(s.own.Place(), "current") }

// current is the attempt that has the account, or had it when its process was killed; nil if there
// is none.
func (s *accounts) current() (*session, error) {
	var now session
	if err := site.ReadJSON(s.currentFile(), &now); err != nil {
		return nil, site.IgnoreMissing(err)
	}
	return &now, nil
}

// Run waits for the account, and gives it to the attempt until that has ended.
func (s *accounts) Run(id string, stop <-chan os.Signal, log *site.Logbook, begun func() error) error {
	if err := begun(); err != nil {
		return err
	}
	type taken struct {
		lock macos.Lock
		err  error
	}
	turn := make(chan taken, 1)
	go func() { l, err := macos.Take(s.accountLock()); turn <- taken{l, err} }()
	var account taken
	select {
	case account = <-turn:
	case <-stop:
		return nil
	}
	if account.err != nil {
		return fmt.Errorf("the account cannot be used: %w", account.err)
	}
	defer account.lock.Unlock()
	if err := s.run(id, stop, log); err != nil {
		log.Say("The step cannot be run on this Mac: %v", err)
	}
	if err := s.recover(); err != nil {
		log.Say("The account on this Mac cannot be cleaned: %v", err)
	}
	return nil
}

// run prepares the account, and runs the runner to its end.
func (s *accounts) run(id string, stop <-chan os.Signal, log *site.Logbook) error {
	a, err := s.Read(id)
	if err != nil {
		return err
	}
	places, caches, err := s.places(a.Mounts)
	if err != nil {
		return err
	}
	env, err := surroundings(s.own, a.Image)
	if err != nil {
		return err
	}
	if err := s.prepare(id, caches); err != nil {
		return fmt.Errorf("preparing the account: %w", err)
	}
	program := a.Command[0]
	if name, ok := strings.CutPrefix(program, runner.Inside.Store+"/"); ok && filepath.IsLocal(name) {
		program = filepath.Join(places.Store, name)
	}
	confines, err := json.Marshal(runner.Confines{Places: places, Memory: s.memoryFile(id), Network: a.Network})
	if err != nil {
		return err
	}
	if err := bound(s.own, a.Processes); err != nil {
		return err
	}
	c := exec.Command(program, append(a.Command[1:], string(confines))...)
	c.Dir, c.Env = s.own.Home, env
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	errOut, err := c.StderrPipe()
	if err != nil {
		return err
	}
	if _, err := c.StdinPipe(); err != nil { // it closes when this process ends, and then the runner ends too
		return err
	}
	select {
	case <-stop:
		return nil
	default:
	}
	if err := c.Start(); err != nil {
		return err
	}
	ended := make(chan struct{})
	go func() {
		select {
		case <-stop:
			_ = c.Process.Kill() // before the step's processes, so it writes no record of their end
		case <-ended:
		}
	}()
	var copying sync.WaitGroup
	copying.Go(func() { log.Copy(runner.FrameOutput, out) })
	copying.Go(func() { log.Copy(runner.FrameError, errOut) })
	copying.Wait()
	_ = c.Wait() // how the step ended is in the runner's record
	close(ended)
	return nil
}

// bound limits how many processes the step can have at once, and puts it behind the owner's programs.
func bound(own *macos.Account, processes int64) error {
	if err := unix.Setpriority(unix.PRIO_PROCESS, 0, courtesy); err != nil {
		return fmt.Errorf("setting the priority: %w", err)
	}
	if processes <= 0 {
		return nil
	}
	others, err := own.Processes()
	if err != nil {
		return err
	}
	var now unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NPROC, &now); err != nil {
		return err
	}
	now.Cur = min(uint64(processes)+uint64(others), now.Max)
	if err := unix.Setrlimit(unix.RLIMIT_NPROC, &now); err != nil {
		return fmt.Errorf("limiting the number of processes: %w", err)
	}
	return nil
}

// prepare gives the account to an attempt: nothing of what was there before, a copy of the
// environment, and the caches.
func (s *accounts) prepare(id string, caches []mount) error {
	if err := s.recover(); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s.Tidy(map[string]string{site.Helper: filepath.Base(self)}, s.own.Place())
	if err := s.own.EndAll(); err != nil {
		return err
	}
	group, err := macos.OwnGroup()
	if err != nil {
		return err
	}
	if err := s.own.Empty(); err != nil {
		return err
	}
	now, err := json.Marshal(session{s.Installation, id, group, caches})
	if err != nil {
		return err
	}
	if err := site.Replace(s.currentFile(), now); err != nil {
		return err
	}
	from := filepath.Join(s.Attempt(id), home)
	if err := errors.Join(s.own.PutIn(from), macos.Delete(from), s.own.Reach(s.own.Work(), true)); err != nil {
		return err
	}
	for _, m := range caches {
		if err := s.putIn(m); err != nil {
			return err
		}
	}
	return nil
}

// putIn moves a cache to its place in the home directory. The first time, there is none, and it
// begins with what the environment has there.
func (s *accounts) putIn(m mount) error {
	if !site.Exists(m.Volume) {
		return s.own.Reach(m.At, true)
	}
	if err := s.own.Reach(filepath.Dir(m.At), true); err != nil {
		return err
	}
	if err := macos.Delete(m.At); err != nil {
		return err
	}
	return macos.Move(m.Volume, m.At)
}

// recover takes the account from the attempt that has it: the caches go back, and what the step left
// becomes a part of the attempt. It is called with the lock of the account, and finishes what a
// process had begun that was killed. What cannot be saved is lost, and the attempt's log says so:
// the next step needs the account.
func (s *accounts) recover() error {
	if err := s.own.Open(); err != nil {
		return err
	}
	now, err := s.current()
	if err != nil || now == nil {
		return err
	}
	if err := s.own.EndAll(now.Group); err != nil {
		return err
	}
	problems := []error{s.own.Unshare()}
	for i := len(now.Mounts) - 1; i >= 0; i-- { // one can be inside another
		problems = append(problems, s.putBack(now.Mounts[i]))
	}
	of := at(s.own, now.Installation)
	if dir := of.Attempt(now.Attempt); site.Exists(dir) && !site.Exists(filepath.Join(dir, left)) {
		part := filepath.Join(dir, "part")
		err := s.own.TakeOut(part)
		if err == nil {
			err = os.Rename(part, filepath.Join(dir, left))
		}
		problems = append(problems, err)
	}
	if err := errors.Join(problems...); err != nil {
		if log, failed := of.Logbook(now.Attempt); failed == nil {
			log.Say("After the step, not everything on this Mac could be kept: %v", err)
			log.Close()
		}
	}
	return os.Remove(s.currentFile())
}

// putBack moves a cache from its place in the home directory to its volume. One that the step has
// deleted is gone.
func (s *accounts) putBack(m mount) error {
	if site.Exists(m.Volume) { // it is back already
		return nil
	}
	err := s.own.Reach(m.At, false)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err := errors.Join(err, os.MkdirAll(filepath.Dir(m.Volume), 0o700)); err != nil {
		return err
	}
	if err := macos.Move(m.At, m.Volume); err != nil { // half a cache is worse than none
		return errors.Join(err, macos.Delete(m.Volume))
	}
	return nil
}
