package docker

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/gotry-io/tugg/internal/engine/enginetest"
)

// TestInterrupted runs a Docker inside Docker, to shut it down and to cut its power without
// harm to what runs on this machine. The outer container needs all rights, so the test is
// asked for by name: make inside.
func TestInterrupted(t *testing.T) {
	for name, stop := range map[string][]string{"shut down": {"stop", "--time", "60"}, "power cut": {"kill"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, inner := inside(t)
			enginetest.TestInterrupted(t, e, enginetest.Outside{}, func(t *testing.T) {
				command(t, append(stop, inner)...)
				command(t, "start", inner)
				answers(t, e)
			})
		})
	}
}

// TestInside runs the tests that every engine has to pass in the inner Docker. A new
// installation of Docker stores images in another way than one that was updated for years, so
// this one can differ from the Docker of this machine.
func TestInside(t *testing.T) {
	e, _ := inside(t)
	info, err := e.api.Info(t.Context(), client.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("images are stored by %s %v", info.Info.Driver, info.Info.DriverStatus)
	follows(t, e)
}

// inside starts a Docker inside Docker.
func inside(t *testing.T) (*Engine, string) {
	t.Helper()
	image := os.Getenv("TUGG_TEST_DOCKER_IMAGE")
	if image == "" {
		t.Skip("TUGG_TEST_DOCKER_IMAGE names no image of Docker, such as docker:29-dind")
	}
	socket(t)
	inner := "tugg-test-" + strings.ToLower(rand.Text()[:8])
	t.Cleanup(func() { command(t, "rm", "--force", "--volumes", inner) })
	command(t, "run", "--detach", "--privileged", "--name", inner, "--memory", "3g", "--env", "DOCKER_TLS_CERTDIR=", image)
	e, err := NewWhole("test", Socket(throughCommand(t, "docker", "exec", "--interactive", inner, "docker", "system", "dial-stdio")), nobody)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	answers(t, e)
	return e, inner
}

func command(t *testing.T, args ...string) {
	t.Helper()
	if text, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, text)
	}
}

func answers(t *testing.T, e *Engine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for {
		_, err := e.api.Ping(ctx, client.PingOptions{})
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the inner Docker does not answer: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// throughCommand makes a socket. Every connection to it is the input and output of a command.
func throughCommand(t *testing.T, name string, args ...string) string {
	// The path of a socket can have about 100 characters, and t.TempDir gives longer ones.
	dir, err := os.MkdirTemp("", "tugg")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background()) // t.Context() ends before the cleanups that need this
	t.Cleanup(func() { l.Close(); stop(); os.RemoveAll(dir) })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				c := exec.CommandContext(ctx, name, args...)
				in, err := c.StdinPipe()
				if err != nil {
					return
				}
				c.Stdout = conn
				if c.Start() != nil {
					return
				}
				go func() { io.Copy(in, conn); in.Close() }()
				c.Wait()
			}()
		}
	}()
	return path
}
