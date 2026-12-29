package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/coordinator"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/docker"
	"github.com/gotry-io/tugg/internal/engine/mac"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/login"
	"github.com/gotry-io/tugg/internal/payload"
	"github.com/gotry-io/tugg/internal/ssh"
)

// longestSocket is how long a socket's path can be on macOS. On Linux it is a little more.
const longestSocket = 103

// coordinator runs until it is asked to stop.
func (c *command) coordinator(ctx context.Context) error {
	if len(c.socket()) > longestSocket {
		return fmt.Errorf("the path of the coordinator's directory is too long for a socket in it: %s", c.dir)
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	installation, err := installation(filepath.Join(c.dir, "installation"))
	if err != nil {
		return err
	}
	links := links(installation)
	// Connections are made by a coordinator that has the lock. So what is there before the first
	// one was left by one that was killed.
	empty := sync.OnceValue(func() error { return os.RemoveAll(links) })
	ready := func() error { return errors.Join(empty(), os.MkdirAll(links, 0o700)) }
	reach := func(ctx context.Context, w ledger.Worker) (coordinator.Machine, error) {
		if err := ready(); err != nil {
			return nil, err
		}
		return connect(ctx, installation, links, w)
	}
	k, err := coordinator.Open(coordinator.Options{
		Dir:     c.dir,
		Runner:  payload.Runner,
		Connect: reach,
		Virtual: func(ctx context.Context, w ledger.Worker) (coordinator.Virtual, error) {
			if err := ready(); err != nil {
				return nil, err
			}
			return connectVirtual(ctx, installation, links, w)
		},
		Discover: func(ctx context.Context, w *ledger.Worker) error {
			return findEngine(ctx, w, func(w ledger.Worker) error {
				m, err := reach(ctx, w)
				if err != nil {
					return err
				}
				defer m.Close()
				_, err = m.Describe(ctx)
				return err
			})
		},
	})
	if err != nil {
		return err
	}
	// The lock of the coordinator says that no other one listens here.
	if err := os.Remove(c.socket()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, k.Close())
	}
	l, err := net.Listen("unix", c.socket())
	if err != nil {
		return errors.Join(err, k.Close())
	}
	if err := os.Chmod(c.socket(), 0o600); err != nil {
		return errors.Join(err, l.Close(), k.Close())
	}
	server := &http.Server{Handler: k.Handler(), ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(l) }()
	c.say("The coordinator is ready.")
	select {
	case err = <-failed:
	case <-ctx.Done():
		c.say("The coordinator stops. Tasks on workers go on.")
		err = nil
	}
	// Whoever watches a task is told by the end of the connection.
	err = errors.Join(err, server.Close(), k.Close())
	_ = os.Remove(links) // it is empty, unless the next coordinator uses it already
	return err
}

// links is the directory for sockets that lead to workers. A socket's path has a limit of about
// 100 characters, which the directory for temporary files keeps to more easily than the user's.
func links(installation string) string {
	return filepath.Join(os.TempDir(), "tugg-"+installation)
}

// installation reads the name by which workers tell this coordinator from others.
func installation(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		name := strings.ToLower(rand.Text()[:10])
		return name, os.WriteFile(path, []byte(name+"\n"), 0o600)
	}
	return strings.TrimSpace(string(b)), err
}

// findEngine asks a machine how its Docker is reached, and takes the first way that works. An SSH
// server can refuse to forward a socket, and says so only when it is used.
func findEngine(ctx context.Context, w *ledger.Worker, try func(ledger.Worker) error) error {
	var out string
	var err error
	if w.Address == api.Local {
		out, err = here(ctx, docker.Find)
	} else {
		out, err = ssh.Script(ctx, w.Address, docker.Find)
	}
	if err != nil {
		if strings.HasSuffix(err.Error(), docker.NoneRuns) {
			err = fmt.Errorf("%w: %w", coordinator.ErrNoContainers, err)
		}
		err = fmt.Errorf("%s: %w", w.Name, err)
		if w.Address != api.Local && ssh.Asks(err) {
			err = api.Asks{Reason: err}
		}
		return err
	}
	var problems []error
	for line := range strings.Lines(out) {
		way := strings.Fields(line)
		if len(way) < 2 || way[0] != "socket" && way[0] != "command" {
			return fmt.Errorf("%s: looking for its Docker, the machine answers %q", w.Name, line)
		}
		if w.Socket, w.Command = "", nil; way[0] == "socket" {
			w.Socket = strings.TrimPrefix(strings.TrimSpace(line), "socket ")
		} else {
			w.Command = way[1:]
		}
		err := try(*w)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		problems = append(problems, fmt.Errorf("through its %s: %w", strings.TrimSpace(line), err))
	}
	return fmt.Errorf("%s: its Docker cannot be used: %w", w.Name, errors.Join(problems...))
}

// here runs a shell script on this machine.
func here(ctx context.Context, script string) (string, error) {
	c := exec.CommandContext(ctx, "sh", "-s")
	c.Stdin = strings.NewReader(script)
	out, err := c.Output()
	var end *exec.ExitError
	if errors.As(err, &end) && len(end.Stderr) > 0 {
		err = errors.New(strings.TrimSpace(string(end.Stderr)))
	}
	return string(out), err
}

// A near machine is that of the coordinator.
type near struct{ engine.Engine }

func (near) Load(ctx context.Context) (load.Load, error) { return load.Here(ctx) }

// A far machine is reached through ssh, which has to be stopped with the engine.
type far struct {
	engine.Engine
	ssh *ssh.Connection
}

func (f far) Load(ctx context.Context) (load.Load, error) {
	line, err := f.ssh.Ask(ctx)
	return load.Parse(line), err
}

func (f far) Close() error {
	defer f.ssh.Close()
	return f.Engine.Close()
}

func connect(ctx context.Context, installation, dir string, w ledger.Worker) (coordinator.Machine, error) {
	if w.HasMacs() {
		return connectMacs(ctx, installation, dir, w.Address)
	}
	if w.Address == api.Local {
		dial := docker.Socket(w.Socket)
		if len(w.Command) > 0 {
			dial = func(context.Context) (net.Conn, error) { return ssh.Through(w.Command[0], w.Command[1:]...) }
		}
		e, err := docker.New(installation, dial, login.Find)
		return near{e}, err
	}
	if w.OnMac() {
		return connectMac(ctx, installation, dir, w)
	}
	link, err := ssh.Connect(ctx, w.Address, ssh.Route{Socket: w.Socket, Command: w.Command}, load.Script, dir)
	if err != nil {
		return nil, err
	}
	e, err := docker.New(installation, link.Dial, login.Find)
	if err != nil {
		link.Close()
		return nil, err
	}
	return far{e, link}, nil
}

// connectMac connects to an account that runs steps on the Mac itself.
func connectMac(ctx context.Context, installation, dir string, w ledger.Worker) (coordinator.Machine, error) {
	program, err := payload.Runner("darwin", "arm64")
	if err != nil {
		return nil, err
	}
	link, err := ssh.Connect(ctx, w.Address, ssh.Route{}, load.MacScript, dir)
	if err != nil {
		return nil, err
	}
	e, err := mac.New(installation, link.Command, program, func() error { return nil })
	if err != nil {
		link.Close()
		return nil, err
	}
	return far{e, link}, nil
}
