// Package client talks to the coordinator.
package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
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
	away   func()
}

// ErrAway is returned when no coordinator listens, or when it stops in the middle of an answer.
var ErrAway = errors.New("the coordinator does not answer")

var errNobody = errors.New("nothing listens")

// New does not connect yet. The function is called when the coordinator stops in the middle of
// something that goes on when it is back.
func New(socket string, away func()) *Client {
	var d net.Dialer
	return &Client{socket: socket, away: away, http: &http.Client{Transport: &http.Transport{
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
			return nil, fmt.Errorf("%w (%w on %s)", ErrAway, errNobody, c.socket)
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
	err = errors.New(failure.Error)
	if failure.Asks {
		err = api.Asks{Reason: err}
	}
	return nil, err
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
	if err := json.NewDecoder(r.Body).Decode(answer); err != nil {
		return fmt.Errorf("%w: %w", ErrAway, err)
	}
	return nil
}

// persist repeats something until the coordinator has answered. It has to be something that can
// be repeated.
func (c *Client) persist(ctx context.Context, do func(here func()) error) error {
	told := false
	for {
		err := do(func() { told = false })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, ErrAway) {
			return err
		}
		if !told {
			told = true
			c.away()
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Submit sends the files that the coordinator lacks, and then the task. The files are below
// root. If the coordinator stops meanwhile, it cannot be known whether it has the task, so the
// same request is sent again, and its key keeps it from becoming two tasks.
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
	r.Key = rand.Text()
	var missing []api.Content
	ask := func() error { return c.ask(ctx, http.MethodPost, api.PathMissing, contents, &missing) }
	err := ask()
	if err != nil && (errors.Is(err, errNobody) || !errors.Is(err, ErrAway)) {
		return api.Task{}, err // if nobody is there from the beginning, waiting may be in vain
	}
	var t api.Task
	asked := err == nil
	err = c.persist(ctx, func(func()) error {
		if !asked {
			if err := ask(); err != nil {
				return err
			}
		}
		asked = false
		if len(missing) > 0 {
			if err := c.send(ctx, missing, paths); err != nil {
				return fmt.Errorf("sending files: %w", err)
			}
		}
		return c.ask(ctx, http.MethodPost, api.PathTasks, r, &t)
	})
	return t, err
}

func (c *Client) send(ctx context.Context, missing []api.Content, paths map[string]string) error {
	out, in := io.Pipe()
	unreadable := make(chan error, 1)
	go func() {
		err := send(in, missing, paths)
		if errors.Is(err, io.ErrClosedPipe) {
			err = nil // nobody reads any more, which is not the fault of a file
		}
		in.CloseWithError(err)
		unreadable <- err
	}()
	answer, err := c.do(ctx, http.MethodPost, api.PathFiles, out)
	out.Close()
	if file := <-unreadable; file != nil {
		return file
	}
	if err != nil {
		return err
	}
	return answer.Body.Close()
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
		h := sha256.New()
		_, err = io.CopyN(io.MultiWriter(w, h), f, one.Size)
		f.Close()
		if errors.Is(err, io.EOF) || err == nil && hex.EncodeToString(h.Sum(nil)) != one.Sum {
			return fmt.Errorf("%s has changed since this command began; give it again", paths[one.Sum])
		}
		if err != nil {
			return err
		}
	}
	return w.Flush()
}

// Watch passes on the events of a task until it has ended, and returns how. When the
// coordinator is started again meanwhile, it goes on where it was.
func (c *Client) Watch(ctx context.Context, task int64, each func(api.Event) error) (end api.Task, err error) {
	seen := 0
	err = c.persist(ctx, func(here func()) error {
		r, err := c.do(ctx, http.MethodGet, api.PathTasks+"/"+strconv.FormatInt(task, 10)+"/events?skip="+strconv.Itoa(seen), nil)
		if err != nil {
			return err
		}
		defer r.Body.Close()
		here()
		in := json.NewDecoder(r.Body)
		for {
			var e api.Event
			if err := in.Decode(&e); err != nil {
				return ErrAway
			}
			if e.Kind == api.EventEnd && e.Task != nil {
				end = *e.Task
				return nil
			}
			seen++
			if err := each(e); err != nil {
				return err
			}
		}
	})
	return end, err
}

// Fetch writes the outputs of a task into a directory. What is newer there than the command,
// which was given at some time, is somebody's work or the output of a later command. It stays,
// and Fetch returns the names.
//
// So that outputs do not count as newer than a command that was given after theirs, they get
// the time of their command. For make they are then newer than the sources they were made from,
// and older than what was changed meanwhile.
func (c *Client) Fetch(ctx context.Context, root string, outputs []runner.File, given time.Time) (kept []string, err error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	for _, f := range outputs {
		if newer(r, f, given) {
			kept = append(kept, f.Path)
			continue
		}
		if err := c.persist(ctx, func(func()) error { return c.fetch(ctx, r, f, given) }); err != nil {
			return kept, fmt.Errorf("%s: %w", f.Path, err)
		}
	}
	return kept, nil
}

// newer says whether there is something newer that is not the same.
func newer(root *os.Root, f runner.File, given time.Time) bool {
	name := filepath.FromSlash(f.Path)
	info, err := root.Lstat(name)
	if err != nil || !info.ModTime().After(given) {
		return false
	}
	if f.Link != "" {
		to, err := root.Readlink(name)
		return err != nil || to != f.Link
	}
	if !info.Mode().IsRegular() {
		return true
	}
	r, err := root.Open(name)
	if err != nil {
		return true
	}
	defer r.Close()
	h := sha256.New()
	_, err = io.Copy(h, r)
	return err != nil || hex.EncodeToString(h.Sum(nil)) != f.Sum
}

func (c *Client) fetch(ctx context.Context, root *os.Root, f runner.File, given time.Time) error {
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
	_, err = io.Copy(io.MultiWriter(w, h), body{r.Body})
	if err == nil && hex.EncodeToString(h.Sum(nil)) != f.Sum {
		err = errors.New("it did not arrive complete")
	}
	if err = errors.Join(err, w.Close()); err == nil {
		err = errors.Join(root.Chtimes(part, given, given), root.Rename(part, name))
	}
	if err != nil {
		return errors.Join(err, root.Remove(part))
	}
	return nil
}

// A body tells a coordinator that has stopped from a full disk here.
type body struct{ io.Reader }

func (b body) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("%w: %w", ErrAway, err)
	}
	return n, err
}

// Tasks returns the latest tasks and all that have not ended, the newest first.
func (c *Client) Tasks(ctx context.Context) (all []api.Task, err error) {
	err = c.ask(ctx, http.MethodGet, api.PathTasks, nil, &all)
	return all, err
}

// Task returns one task.
func (c *Client) Task(ctx context.Context, task int64) (t api.Task, err error) {
	err = c.ask(ctx, http.MethodGet, api.PathTasks+"/"+strconv.FormatInt(task, 10), nil, &t)
	return t, err
}

// Cancel ends a task.
func (c *Client) Cancel(ctx context.Context, task int64) error {
	return c.ask(ctx, http.MethodPost, api.PathTasks+"/"+strconv.FormatInt(task, 10)+"/cancel", nil, nil)
}

// Workers lists the workers. With now, it takes some seconds, and says what is used at this moment.
func (c *Client) Workers(ctx context.Context, now bool) (all []api.Worker, err error) {
	path := api.PathWorkers
	if now {
		path += "?now=1"
	}
	err = c.ask(ctx, http.MethodGet, path, nil, &all)
	return all, err
}

// ConfigProblem says what is wrong with the file in which the owner says how much of each machine tugg may
// use, if anything is.
func (c *Client) ConfigProblem(ctx context.Context) (string, error) {
	var config api.Config
	err := c.ask(ctx, http.MethodGet, api.PathConfig, nil, &config)
	return config.Problem, err
}

// AddWorker adds one, or looks at it anew.
func (c *Client) AddWorker(ctx context.Context, w api.NewWorker) (added api.Worker, err error) {
	err = c.ask(ctx, http.MethodPost, api.PathWorkers, w, &added)
	return added, err
}

// RemoveWorker removes everything of tugg from a worker, and forgets it. For one that is lost, it
// does only the latter.
func (c *Client) RemoveWorker(ctx context.Context, name string, lost bool) error {
	path := api.PathWorkers + "?name=" + url.QueryEscape(name)
	if lost {
		path += "&lost=1"
	}
	return c.ask(ctx, http.MethodDelete, path, nil, nil)
}
