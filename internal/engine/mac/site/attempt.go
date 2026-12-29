//go:build darwin && arm64

package site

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

// Begun is what is written down of an attempt.
type Begun struct {
	engine.Attempt
	Image string // under its environment
}

const (
	startingTime = 40 * time.Second
	brokenAfter  = time.Hour // no operation takes that long
)

// Read finds what was written down of an attempt.
func (s *Site) Read(id string) (a Begun, err error) {
	return a, ReadJSON(filepath.Join(s.Attempt(id), "attempt.json"), &a)
}

// begin makes an attempt and starts the process that sees to it.
func (s *Site) begin(a engine.Attempt) error {
	dir := s.Attempt(a.ID)
	if a.ID == "" || len(a.Command) == 0 {
		return errors.New("an attempt has a name and a command")
	}
	b := Begun{Attempt: a, Image: a.From.Image}
	if a.From.Environment != "" {
		var err error
		if b.Image, err = s.ImageOf(a.From.Environment); err != nil {
			return err
		}
	}
	if b.Image != "" {
		if _, err := s.Resolve(b.Image); err != nil {
			if errors.Is(err, engine.ErrNoImage) { // it was updated, so the environment cannot be used
				return engine.ErrUnknown
			}
			return err
		}
	}
	if _, err := s.Places(a.Mounts); err != nil {
		return err
	}
	if !Exists(dir) {
		if err := Make(dir, func(dir string) error {
			if err := s.Fill(dir, b); err != nil {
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
			)
		}); err != nil {
			return err
		}
	}
	if Exists(filepath.Join(dir, "started")) {
		return nil
	}
	return s.launch(a.ID)
}

// launch starts the process of an attempt, and returns when the attempt has begun.
func (s *Site) launch(id string) error {
	program, err := s.Program()
	if err != nil {
		return err
	}
	in, err := json.Marshal(Request{ID: id})
	if err != nil {
		return err
	}
	ready, tell, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ready.Close()
	c := exec.Command(program, Word, s.Installation, supervise)
	c.Dir, c.Env = "/", []string{"HOME=" + os.Getenv("HOME")}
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

// A Logbook is the log of an attempt.
type Logbook struct {
	mu   sync.Mutex
	file *os.File
}

// Logbook opens the log of an attempt to write in it.
func (s *Site) Logbook(id string) (*Logbook, error) {
	file, err := os.OpenFile(filepath.Join(s.Attempt(id), "log"), os.O_APPEND|os.O_WRONLY, 0)
	return &Logbook{file: file}, err
}

// Close ends the use of the log.
func (l *Logbook) Close() error { return l.file.Close() }

// Write adds a frame.
func (l *Logbook) Write(kind byte, text []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.file.Write(runner.Frame(kind, text)) // when the disk is full, the step has other troubles
}

// Say adds a line of tugg's own.
func (l *Logbook) Say(format string, a ...any) {
	l.Write(runner.FrameError, fmt.Appendf(nil, "tugg: "+format+"\n", a...))
}

// Copy adds everything that comes from a reader.
func (l *Logbook) Copy(kind byte, from io.Reader) {
	b := make([]byte, runner.FrameText)
	for {
		n, err := from.Read(b)
		if n > 0 {
			l.Write(kind, b[:n])
		}
		if err != nil {
			return
		}
	}
}

// supervise sees to an attempt from its beginning to its end. Begin waits until the output is closed.
func (s *Site) supervise(id string) error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT)
	signal.Ignore(syscall.SIGHUP)
	dir := s.Attempt(id)
	mine, ok, err := macos.TakeNow(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	if !ok {
		return nil // Begin was asked twice at once, and the other one has it
	}
	defer mine.Unlock()
	mark := filepath.Join(dir, "started")
	started, err := os.OpenFile(mark, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	log, err := s.Logbook(id)
	if err != nil {
		return err
	}
	defer log.Close()
	if err := started.Close(); err != nil {
		return err
	}
	begun := false
	err = s.Run(id, stop, log, func() error { begun = true; return hush() })
	switch {
	case err != nil && !begun: // Begin can be asked again
		return errors.Join(err, os.Remove(mark))
	case err != nil:
		log.Say("The step cannot be run on this Mac: %v", err)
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

// Tidy deletes what operations have left that broke off, and the programs of other versions of tugg, whose
// names begin with one of these. None of it does harm, so it can stay if it cannot be deleted.
func (s *Site) Tidy(programs map[string]string, dirs ...string) {
	dirs = append(dirs, s.Dir, filepath.Join(s.Dir, Attempts), filepath.Join(s.Dir, Volumes), filepath.Join(s.Dir, Environments))
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			other := false
			for prefix, now := range programs {
				other = other || strings.HasPrefix(e.Name(), prefix) && e.Name() != now
			}
			broken := strings.HasPrefix(e.Name(), Unfinished) || strings.HasPrefix(e.Name(), trash)
			if other && dir == s.Dir || broken && time.Since(info.ModTime()) > brokenAfter {
				_ = macos.Delete(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// Replace writes a file so that it is there completely or not at all.
func Replace(path string, b []byte) error {
	w, err := os.CreateTemp(filepath.Dir(path), Unfinished)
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
