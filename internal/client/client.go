// Package client talks to the coordinator.
package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/runner"
)

// A Client uses the coordinator that listens on a Unix socket.
type Client struct {
	http   *http.Client
	socket string
}

// ErrAway is returned when no coordinator listens, or when it stops in the middle of an answer.
var ErrAway = errors.New("the coordinator does not answer")

// New does not connect yet.
func New(socket string) *Client {
	var d net.Dialer
	return &Client{socket: socket, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.DialContext(ctx, "unix", socket) },
	}}}
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://tugg"+path, body)
	if err != nil {
		return nil, err
	}
	answer, err := c.http.Do(r)
	if err != nil {
		var dial *net.OpError
		if errors.As(err, &dial) && dial.Op == "dial" {
			return nil, fmt.Errorf("%w (nothing listens on %s)", ErrAway, c.socket)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", ErrAway, err)
	}
	if answer.StatusCode == http.StatusOK {
		return answer, nil
	}
	defer answer.Body.Close()
	var failure api.Failure
	if err := json.NewDecoder(io.LimitReader(answer.Body, 1<<20)).Decode(&failure); err != nil || failure.Error == "" {
		return nil, fmt.Errorf("the coordinator answered %s", answer.Status)
	}
	return nil, errors.New(failure.Error)
}

func (c *Client) ask(ctx context.Context, method, path string, question, answer any) error {
	var body io.Reader
	if question != nil {
		b, err := json.Marshal(question)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if answer == nil {
		return nil
	}
	return json.NewDecoder(r.Body).Decode(answer)
}

// Submit sends the files that the coordinator lacks, and then the task. The files are below root.
func (c *Client) Submit(ctx context.Context, root string, r api.Request) (api.Task, error) {
	paths := map[string]string{}
	var contents []api.Content
	add := func(files []runner.File) {
		for _, f := range files {
			if f.Link == "" && paths[f.Sum] == "" {
				paths[f.Sum] = filepath.Join(root, filepath.FromSlash(f.Path))
				contents = append(contents, api.Content{Sum: f.Sum, Size: f.Size})
			}
		}
	}
	add(r.Step.Files)
	for _, in := range r.Environment.Install {
		add(in.Files)
	}
	var missing []api.Content
	if err := c.ask(ctx, http.MethodPost, api.PathMissing, contents, &missing); err != nil {
		return api.Task{}, err
	}
	if len(missing) > 0 {
		out, in := io.Pipe()
		go func() { in.CloseWithError(send(in, missing, paths)) }()
		answer, err := c.do(ctx, http.MethodPost, api.PathFiles, out)
		out.Close()
		if err != nil {
			return api.Task{}, fmt.Errorf("sending files: %w", err)
		}
		answer.Body.Close()
	}
	var t api.Task
	err := c.ask(ctx, http.MethodPost, api.PathTasks, r, &t)
	return t, err
}

func send(to io.Writer, all []api.Content, paths map[string]string) error {
	w := bufio.NewWriterSize(to, 256<<10)
	for _, one := range all {
		if err := json.NewEncoder(w).Encode(one); err != nil {
			return err
		}
		f, err := os.Open(paths[one.Sum])
		if err != nil {
			return err
		}
		_, err = io.CopyN(w, f, one.Size)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s changed while it was sent: %w", paths[one.Sum], err)
		}
	}
	return w.Flush()
}

// Watch passes on the events of a task until it has ended, and returns how. When the
// coordinator is started again meanwhile, it goes on where it was.
func (c *Client) Watch(ctx context.Context, task int64, each func(api.Event) error, away func()) (api.Task, error) {
	seen := 0
	told := false
	for {
		err := func() error {
			r, err := c.do(ctx, http.MethodGet, api.PathTasks+"/"+strconv.FormatInt(task, 10)+"/events?skip="+strconv.Itoa(seen), nil)
			if err != nil {
				return err
			}
			defer r.Body.Close()
			told = false
			in := json.NewDecoder(r.Body)
			for {
				var e api.Event
				if err := in.Decode(&e); err != nil {
					return ErrAway
				}
				if e.Kind == api.EventEnd && e.Task != nil {
					return ended{*e.Task}
				}
				seen++
				if err := each(e); err != nil {
					return stopped{err}
				}
			}
		}()
		var end ended
		var stop stopped
		switch {
		case errors.As(err, &end):
			return end.Task, nil
		case errors.As(err, &stop):
			return api.Task{}, stop.error
		case ctx.Err() != nil:
			return api.Task{}, ctx.Err()
		case !errors.Is(err, ErrAway):
			return api.Task{}, err
		}
		if !told {
			told = true
			away()
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return api.Task{}, ctx.Err()
		}
	}
}

type ended struct{ api.Task }

func (ended) Error() string { return "the task has ended" }

type stopped struct{ error }

// Fetch writes the outputs of a task into the project.
func (c *Client) Fetch(ctx context.Context, root string, outputs []runner.File) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range outputs {
		if err := c.fetch(ctx, r, f); err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
	}
	return nil
}

func (c *Client) fetch(ctx context.Context, root *os.Root, f runner.File) error {
	name := filepath.FromSlash(f.Path)
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	if f.Link != "" {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return root.Symlink(f.Link, name)
	}
	r, err := c.do(ctx, http.MethodGet, api.PathFiles+"?sum="+url.QueryEscape(f.Sum), nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	mode := os.FileMode(0o644)
	if f.Exec {
		mode = 0o755
	}
	part := name + ".tugg-part"
	w, err := root.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(w, h), r.Body)
	if err == nil && hex.EncodeToString(h.Sum(nil)) != f.Sum {
		err = errors.New("it did not arrive complete")
	}
	if err = errors.Join(err, w.Close()); err == nil {
		err = root.Rename(part, name)
	}
	if err != nil {
		return errors.Join(err, root.Remove(part))
	}
	return nil
}

// Tasks returns the latest tasks, the newest first.
func (c *Client) Tasks(ctx context.Context) (all []api.Task, err error) {
	err = c.ask(ctx, http.MethodGet, api.PathTasks, nil, &all)
	return all, err
}

// Cancel ends a task.
func (c *Client) Cancel(ctx context.Context, task int64) error {
	return c.ask(ctx, http.MethodPost, api.PathTasks+"/"+strconv.FormatInt(task, 10)+"/cancel", nil, nil)
}

// Workers lists the workers.
func (c *Client) Workers(ctx context.Context) (all []api.Worker, err error) {
	err = c.ask(ctx, http.MethodGet, api.PathWorkers, nil, &all)
	return all, err
}

// AddWorker adds one, or changes what tugg may use there.
func (c *Client) AddWorker(ctx context.Context, w api.Worker) (added api.Worker, err error) {
	err = c.ask(ctx, http.MethodPost, api.PathWorkers, w, &added)
	return added, err
}

// RemoveWorker removes everything of tugg from a worker.
func (c *Client) RemoveWorker(ctx context.Context, name string) error {
	return c.ask(ctx, http.MethodDelete, api.PathWorkers+"?name="+url.QueryEscape(name), nil, nil)
}
