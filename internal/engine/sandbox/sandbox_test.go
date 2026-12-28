package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/enginetest"
	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/ssh"
)

// A lab is an account of tugg's on a Mac. TUGG_TEST_MAC is its address for ssh, such as
// tugg@mac.example.com. Its home directory is emptied and its processes are ended, so it must be
// used for nothing else; the engine refuses any that is not called tugg.
type lab struct {
	*Engine
	at         string
	dir        string // a short one, for sockets
	connection *ssh.Connection
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{at: os.Getenv("TUGG_TEST_MAC")}
	if l.at == "" {
		t.Skip("TUGG_TEST_MAC names no account of tugg's on a Mac")
	}
	var err error
	if l.dir, err = os.MkdirTemp("", "tugg"); err != nil {
		t.Fatal(err)
	}
	l.connect(t)
	t.Cleanup(func() { l.connection.Close(); os.RemoveAll(l.dir) })
	l.Engine = l.installation(t, enginetest.Build(t, "darwin", "arm64", "./cmd/tugg-runner"))
	return l
}

func (l *lab) connect(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := ssh.Connect(ctx, l.at, ssh.Route{}, "echo", l.dir)
	if err != nil {
		t.Fatal(err)
	}
	l.connection = c
}

func (l *lab) reconnect(t *testing.T) {
	t.Helper()
	l.connection.Close()
	l.connect(t)
}

func (l *lab) installation(t *testing.T, program []byte) *Engine {
	t.Helper()
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), l.command, program, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (l *lab) command(ctx context.Context, script string) *exec.Cmd {
	return l.connection.Command(ctx, script)
}

// shell runs a script under the account.
func (l *lab) shell(ctx context.Context, script string) (string, error) {
	text, err := l.connection.Command(ctx, script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, text)
	}
	return string(text), nil
}

func (l *lab) place(folder, id string) string {
	return fmt.Sprintf("%s/%s/%s", l.folder, folder, id)
}

func (l *lab) outside() enginetest.Outside {
	return enginetest.Outside{
		Mac: true,
		Stop: func(ctx context.Context, attempt string) error {
			// The process that has the lock is asked, as macOS does when it shuts down.
			_, err := l.shell(ctx, fmt.Sprintf(`kill -TERM $(lsof -t "%s/lock")`, l.place("attempts", attempt)))
			return err
		},
		Start: func(ctx context.Context, attempt string) error {
			c := l.connection.Command(ctx, fmt.Sprintf(`exec "%s/%s" mac %s supervise`, l.folder, l.helper, l.name))
			c.Stdin = strings.NewReader(`{"id":"` + attempt + `"}` + "\n")
			return c.Run()
		},
		Harm: func(ctx context.Context, volume, file string) error {
			_, err := l.shell(ctx, fmt.Sprintf(`printf X | dd of="%s/%s" conv=notrunc 2>&1`, l.place("volumes", volume), file))
			return err
		},
	}
}

// gone checks that nothing is left when all was removed.
func (l *lab) gone(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if text, err := l.shell(ctx, fmt.Sprintf(`ls -d "%s" 2>/dev/null || echo gone`, l.folder)); err != nil || strings.TrimSpace(text) != "gone" {
		t.Errorf("when all is removed, there is still something: %s %v", text, err)
	}
}

func TestEngine(t *testing.T) {
	l := newLab(t)
	t.Cleanup(func() { l.gone(t) })
	enginetest.Test(t, l, l.outside())
}

func TestMac(t *testing.T) {
	l := newLab(t)
	t.Cleanup(func() { l.gone(t) })
	enginetest.TestMac(t, l, enginetest.Mac{
		Outside: l.outside(), Shell: l.shell, Reconnect: l.reconnect, Other: l.installation(t, l.program),
	})
}

// What broke off or was damaged is made again, and what nobody needs is deleted.
func TestLeftovers(t *testing.T) {
	l := newLab(t)
	t.Cleanup(func() { l.gone(t) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	bring := func(e *Engine) error {
		return errors.Join(e.Import(ctx, "runner", runner.InImage, e.program), l.speed(ctx, e))
	}
	if err := bring(l.Engine); err != nil {
		t.Fatal(err)
	}
	if _, err := l.shell(ctx, fmt.Sprintf(`cd "%s"
		for one in %s environments/runner/program; do printf X | dd of=$one seek=100000 bs=1 conv=notrunc 2>/dev/null; done
		mkdir -p attempts/.new-1 volumes/.trash-1 attempts/.new-2; touch helper-old; touch -t 202001010000 attempts/.new-1 volumes/.trash-1`, l.folder, l.helper)); err != nil {
		t.Fatal(err)
	}
	again, err := New(l.name, l.command, l.program, func() error { return nil }) // as after a power cut
	if err != nil {
		t.Fatal(err)
	}
	if err := bring(again); err != nil {
		t.Errorf("what was damaged is still used: %v", err)
	}
	if err := again.Begin(ctx, engine.Attempt{ID: "one", Command: []string{"/usr/bin/true"}}); err != nil {
		t.Error(err)
	}
	if err := again.Follow(ctx, "one", "", func(engine.Entry) error { return nil }); err != nil {
		t.Error(err)
	}
	text, err := l.shell(ctx, fmt.Sprintf(`cd "%s"; find attempts/.* volumes/.* helper-* -maxdepth 0 -name "*[a-z0-9]"`, l.folder))
	if want := "attempts/.new-2\n" + l.helper + "\n"; err != nil || text != want {
		t.Errorf("there are\n%s\n%v; want\n%s", text, err, want)
	}
	for _, item := range must(again.List(ctx)) {
		if err := again.Remove(ctx, item); err != nil {
			t.Error(err)
		}
	}
}

// speed uses the runner that was brought.
func (l *lab) speed(ctx context.Context, e *Engine) error {
	c, err := e.Talk(ctx, engine.Talk{Environment: "runner", Command: []string{runner.InImage, "speed"}})
	if err != nil {
		return err
	}
	defer c.Close()
	text, err := io.ReadAll(c)
	if err == nil && len(text) == 0 {
		err = errors.New("it says nothing")
	}
	return err
}

// Everything under the account ends at once, and with it the connection.
func TestInterrupted(t *testing.T) {
	for name, signal := range map[string]string{"shutdown": "TERM", "power cut": "KILL"} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			enginetest.TestInterrupted(t, l, l.outside(), func(t *testing.T) {
				_, _ = l.shell(t.Context(), "kill -"+signal+" -1") // nobody is left to answer
				l.reconnect(t)
			})
			for _, item := range must(l.List(t.Context())) {
				if err := l.Remove(t.Context(), item); err != nil {
					t.Error(err)
				}
			}
			l.gone(t)
		})
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
