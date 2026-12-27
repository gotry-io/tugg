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
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/payload"
	"github.com/gotry-io/tugg/internal/ssh"
)

// coordinator runs until it is asked to stop.
func (c *command) coordinator(ctx context.Context) error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	installation, err := installation(filepath.Join(c.dir, "installation"))
	if err != nil {
		return err
	}
	// A socket's path has a limit of about 100 characters, which the directory for temporary
	// files keeps to more easily than the user's.
	links := filepath.Join(os.TempDir(), "tugg-"+installation)
	// Connections are made by a coordinator that has the lock. So what is there now was left by
	// one that was killed.
	empty := sync.OnceValue(func() error { return errors.Join(os.RemoveAll(links), os.Mkdir(links, 0o700)) })
	k, err := coordinator.Open(coordinator.Options{
		Dir:      c.dir,
		Runner:   payload.Runner,
		Discover: findEngine,
		Connect: func(ctx context.Context, w ledger.Worker) (engine.Engine, error) {
			if err := empty(); err != nil {
				return nil, err
			}
			return connect(ctx, installation, links, w)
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
	return errors.Join(err, server.Close(), k.Close(), os.RemoveAll(links))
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

func findEngine(ctx context.Context, worker string) (string, error) {
	if worker != api.Local {
		socket, err := ssh.Script(ctx, worker, docker.FindSocket)
		if err != nil {
			return "", fmt.Errorf("%s: %w", worker, err)
		}
		return strings.TrimSpace(socket), nil
	}
	c := exec.CommandContext(ctx, "sh", "-s")
	c.Stdin = strings.NewReader(docker.FindSocket)
	socket, err := c.Output()
	if err != nil {
		var end *exec.ExitError
		if errors.As(err, &end) {
			return "", fmt.Errorf("this computer: %s", strings.TrimSpace(string(end.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(socket)), nil
}

// A link is an engine that is reached through a program that has to be stopped with it.
type link struct {
	engine.Engine
	stop func()
}

func (l link) Close() error {
	defer l.stop()
	return l.Engine.Close()
}

func connect(ctx context.Context, installation, dir string, w ledger.Worker) (engine.Engine, error) {
	if w.Name == api.Local {
		return docker.New(installation, w.Socket)
	}
	socket, stop, err := ssh.Forward(ctx, w.Name, w.Socket, dir)
	if err != nil {
		return nil, err
	}
	e, err := docker.New(installation, socket)
	if err != nil {
		stop()
		return nil, err
	}
	return link{e, stop}, nil
}
