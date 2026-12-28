package docker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/gotry-io/tugg/internal/engine"
)

// maxComplaint bounds what is kept of the error output of a talk.
const maxComplaint = 4 << 10

// A talk is a container whose input and output are connected to this process.
type talk struct {
	engine *Engine
	id     string
	conn   net.Conn
	stop   func() bool
	out    *io.PipeReader
	once   sync.Once
	closed error
}

// Talk starts the container after connecting to it, so that none of its output is missed.
func (e *Engine) Talk(ctx context.Context, t engine.Talk) (io.ReadWriteCloser, error) {
	if len(t.Command) == 0 {
		return nil, errors.New("there is no command")
	}
	mounts, err := e.mounts(t.Mounts)
	if err != nil {
		return nil, err
	}
	id := "talk-" + strings.ToLower(rand.Text())
	image := e.image(engine.KindEnvironment, t.Environment)
	_, err = e.create(ctx, engine.KindTalk, id, image, &container.Config{
		Entrypoint: t.Command[:1], Cmd: t.Command[1:],
		AttachStdin: true, AttachStdout: true, AttachStderr: true, OpenStdin: true, StdinOnce: true,
	}, &container.HostConfig{
		Mounts: mounts, NetworkMode: "none", LogConfig: container.LogConfig{Type: "none"},
		Resources: limited(engine.Memory{Limit: talkMemory}),
	})
	if errdefs.IsNotFound(err) {
		return nil, fmt.Errorf("the environment %s: %w", t.Environment, engine.ErrUnknown)
	}
	if err != nil {
		return nil, fmt.Errorf("creating a container: %w", err)
	}
	c := &talk{engine: e, id: id}
	attached, err := e.api.ContainerAttach(ctx, e.container(id), client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("connecting to a container: %w", err), c.Close())
	}
	c.conn = attached.Conn
	c.stop = context.AfterFunc(ctx, func() { attached.Conn.Close() })
	if _, err := e.api.ContainerStart(ctx, e.container(id), client.ContainerStartOptions{}); err != nil {
		return nil, errors.Join(fmt.Errorf("starting a container: %w", err), c.Close())
	}
	var in *io.PipeWriter
	c.out, in = io.Pipe()
	go func() { in.CloseWithError(c.pass(ctx, attached.Reader, in)) }()
	return c, nil
}

// pass separates the outputs. It returns io.EOF if the command succeeded.
func (c *talk) pass(ctx context.Context, from io.Reader, to io.Writer) error {
	var complaint []byte
	for {
		stream, frame, err := readFrame(from)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if stream == streamOutput {
			if _, err := to.Write(frame); err != nil {
				return err
			}
			continue
		}
		complaint = append(complaint, frame[:min(len(frame), maxComplaint-len(complaint))]...)
	}
	r, err := c.engine.api.ContainerInspect(ctx, c.engine.container(c.id), client.ContainerInspectOptions{})
	for err == nil && r.Container.State != nil && !ended(r.Container.State) {
		// The outputs are closed a moment before the container counts as ended.
		time.Sleep(5 * time.Millisecond)
		r, err = c.engine.api.ContainerInspect(ctx, c.engine.container(c.id), client.ContainerInspectOptions{})
	}
	if err != nil {
		return fmt.Errorf("the connection to a container broke: %w", err)
	}
	if r.Container.State == nil || r.Container.State.ExitCode != 0 {
		return fmt.Errorf("a command of tugg failed on the worker: %s", strings.TrimSpace(string(complaint)))
	}
	return io.EOF
}

func (c *talk) Read(b []byte) (int, error)  { return c.out.Read(b) }
func (c *talk) Write(b []byte) (int, error) { return c.conn.Write(b) }

// Close removes the container.
func (c *talk) Close() error {
	c.once.Do(func() {
		if c.conn != nil {
			c.stop()
			c.conn.Close()
		}
		if c.out != nil {
			c.out.Close()
		}
		// The context of the talk may be over, which is when the container has to go as well.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.closed = c.engine.Remove(ctx, engine.Item{Kind: engine.KindTalk, ID: c.id})
	})
	return c.closed
}
