//go:build darwin && arm64

package mac

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/runner"
)

// begun is what is written down of an attempt.
type begun struct {
	engine.Attempt
	Image string // under its environment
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

const (
	courtesy     = 10 // how far a step stands behind the owner's programs
	startingTime = 20 * time.Second
	brokenAfter  = time.Hour // no operation takes that long
)

func (s *site) accountLock() string { return filepath.Join(s.own.Place(), "account.lock") }
func (s *site) currentFile() string { return filepath.Join(s.own.Place(), "current") }

// current is the attempt that has the account, or had it when its process was killed; nil if there
// is none.
func (s *site) current() (*session, error) {
	var now session
	if err := readJSON(s.currentFile(), &now); err != nil {
		return nil, ignoreMissing(err)
	}
	return &now, nil
}

// begin makes an attempt and starts the process that sees to it.
func (s *site) begin(a engine.Attempt) error {
	dir := s.attempt(a.ID)
	if a.ID == "" || len(a.Command) == 0 {
		return errors.New("an attempt has a name and a command")
	}
	b := begun{Attempt: a, Image: a.From.Image}
	if a.From.Environment != "" {
		var err error
		if b.Image, err = s.imageOf(a.From.Environment); err != nil {
			return err
		}
	}
	if b.Image != "" {
		if _, err := resolve(b.Image); err != nil {
			if errors.Is(err, engine.ErrNoImage) { // it was updated, so the environment cannot be used
				return engine.ErrUnknown
			}
			return err
		}
	}
	if _, _, err := s.places(a.Mounts); err != nil {
		return err
	}
	if !exists(dir) {
		if err := s.make(dir, func(dir string) error {
			home := filepath.Join(dir, "home")
			if a.From.Environment == "" {
				if err := os.Mkdir(home, 0o755); err != nil {
					return err
				}
			} else if err := macos.Clone(filepath.Join(s.environment(a.From.Environment), "home"), home); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return engine.ErrUnknown
				}
				return err
			}
			text, err := json.Marshal(b)
			if err != nil {
				return err
			}
			return errors.Join(
				os.WriteFile(filepath.Join(dir, "attempt.json"), text, 0o600),
				os.WriteFile(filepath.Join(dir, "log"), nil, 0o600),
				os.WriteFile(filepath.Join(dir, "memory"), sum(a.Memory), 0o600),
			)
		}); err != nil {
			return err
		}
	}
	if exists(filepath.Join(dir, "started")) {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := json.Marshal(Request{ID: a.ID})
	if err != nil {
		return err
	}
	ready, tell, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ready.Close()
	c := exec.Command(self, "mac", s.name, supervise)
	c.Dir, c.Env = "/", []string{"HOME=" + s.own.Home}
	c.Stdin, c.Stdout = strings.NewReader(string(in)+"\n"), tell
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // it goes on when the connection ends
	err = c.Start()
	tell.Close()
	if err != nil {
		return err
	}
	if err := ready.SetReadDeadline(time.Now().Add(startingTime)); err != nil {
		return err
	}
	said, err := io.ReadAll(ready)
	if err != nil {
		return fmt.Errorf("the attempt does not start: %w", err)
	}
	if len(said) == 0 {
		return nil
	}
	var why Answer
	if err := json.Unmarshal(said, &why); err != nil {
		return fmt.Errorf("the attempt does not start: %.500q", said)
	}
	return why.Err()
}

// A logbook is the log of an attempt.
type logbook struct {
	mu   sync.Mutex
	file *os.File
}

func (s *site) logbook(id string) (*logbook, error) {
	file, err := os.OpenFile(filepath.Join(s.attempt(id), "log"), os.O_APPEND|os.O_WRONLY, 0)
	return &logbook{file: file}, err
}

func (l *logbook) write(kind byte, text []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.file.Write(frame(kind, text)) // when the disk is full, the step has other troubles
}

func (l *logbook) say(format string, a ...any) {
	l.write(frameError, fmt.Appendf(nil, "tugg: "+format+"\n", a...))
}

func (l *logbook) copy(kind byte, from io.Reader) {
	b := make([]byte, frameText)
	for {
		n, err := from.Read(b)
		if n > 0 {
			l.write(kind, b[:n])
		}
		if err != nil {
			return
		}
	}
}

// supervise sees to an attempt from its beginning to its end. Begin waits until the output is closed.
func (s *site) supervise(id string) error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT)
	signal.Ignore(syscall.SIGHUP)
	dir := s.attempt(id)
	mine, ok, err := macos.TakeNow(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	if !ok {
		return nil // Begin was asked twice at once, and the other one has it
	}
	defer mine.Unlock()
	started, err := os.OpenFile(filepath.Join(dir, "started"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	log, err := s.logbook(id)
	if err != nil {
		return err
	}
	defer log.file.Close()
	if err := errors.Join(started.Close(), hush()); err != nil {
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
		log.say("The account on this Mac cannot be used: %v", account.err)
		return nil
	}
	defer account.lock.Unlock()
	if err := s.run(id, stop, log); err != nil {
		log.say("The step cannot be run on this Mac: %v", err)
	}
	if err := s.recover(); err != nil {
		log.say("The account on this Mac cannot be cleaned: %v", err)
	}
	return nil
}

// hush closes the output, for which Begin waits.
func hush() error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	return errors.Join(unix.Dup2(int(null.Fd()), 1), unix.Dup2(int(null.Fd()), 2))
}

// run prepares the account, and runs the runner to its end.
func (s *site) run(id string, stop <-chan os.Signal, log *logbook) error {
	dir := s.attempt(id)
	var a begun
	if err := readJSON(filepath.Join(dir, "attempt.json"), &a); err != nil {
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
	copying.Go(func() { log.copy(frameOutput, out) })
	copying.Go(func() { log.copy(frameError, errOut) })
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
func (s *site) prepare(id string, caches []mount) error {
	if err := s.recover(); err != nil {
		return err
	}
	s.tidy()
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
	now, err := json.Marshal(session{s.name, id, group, caches})
	if err != nil {
		return err
	}
	if err := replace(s.currentFile(), now); err != nil {
		return err
	}
	from := filepath.Join(s.attempt(id), "home")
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
func (s *site) putIn(m mount) error {
	if !exists(m.Volume) {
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

// tidy deletes what operations have left that broke off, and the programs of other versions of tugg.
// None of it does harm, so it can stay if it cannot be deleted.
func (s *site) tidy() {
	self, err := os.Executable()
	if err != nil {
		return
	}
	for _, dir := range []string{s.own.Place(), s.dir(), filepath.Join(s.dir(), folderAttempts), filepath.Join(s.dir(), folderVolumes), filepath.Join(s.dir(), folderEnvironments)} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			other := strings.HasPrefix(e.Name(), Helper) && e.Name() != filepath.Base(self)
			broken := strings.HasPrefix(e.Name(), unfinished) || strings.HasPrefix(e.Name(), trash)
			if other && dir == s.dir() || broken && time.Since(info.ModTime()) > brokenAfter {
				_ = macos.Delete(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// recover takes the account from the attempt that has it: the caches go back, and what the step left
// becomes a part of the attempt. It is called with the lock of the account, and finishes what a
// process had begun that was killed. What cannot be saved is lost, and the attempt's log says so:
// the next step needs the account.
func (s *site) recover() error {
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
	of := &site{s.own, now.Installation}
	if dir := of.attempt(now.Attempt); exists(dir) && !exists(filepath.Join(dir, left)) {
		part := filepath.Join(dir, "part")
		err := s.own.TakeOut(part)
		if err == nil {
			err = os.Rename(part, filepath.Join(dir, left))
		}
		problems = append(problems, err)
	}
	if err := errors.Join(problems...); err != nil {
		if log, failed := of.logbook(now.Attempt); failed == nil {
			log.say("After the step, not everything on this Mac could be kept: %v", err)
			log.file.Close()
		}
	}
	return os.Remove(s.currentFile())
}

// putBack moves a cache from its place in the home directory to its volume. One that the step has
// deleted is gone.
func (s *site) putBack(m mount) error {
	if exists(m.Volume) { // it is back already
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

// replace writes a file so that it is there completely or not at all.
func replace(path string, b []byte) error {
	w, err := os.CreateTemp(filepath.Dir(path), unfinished)
	if err != nil {
		return err
	}
	defer os.Remove(w.Name())
	_, err = w.Write(b)
	if err := errors.Join(err, w.Sync(), w.Close()); err != nil {
		return err
	}
	return os.Rename(w.Name(), path)
}
