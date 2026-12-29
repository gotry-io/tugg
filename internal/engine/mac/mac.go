// Package mac runs steps on macOS: under an account that belongs to tugg, in the system's sandbox
// (docs/design/macos.md), or each in a machine of its own (docs/design/macos-machines.md). Nothing outside knows
// how it does that.
package mac

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
)

// Engine is one account of tugg's on a Mac.
type Engine struct {
	shell   Shell
	close   func() error
	folder  string
	name    string
	program []byte
	sum     string // its checksum
	helper  string // its name there

	mu      sync.Mutex
	checked bool            // the program there is whole
	have    map[string]bool // environments that were brought there
}

var _ engine.Engine = (*Engine)(nil)

// A Shell prepares a script to run under the account. It is one line without single quotes.
type Shell func(ctx context.Context, script string) *exec.Cmd

// New uses the account that a shell belongs to. The program is the runner for a Mac, which does there
// what this package asks for. The installation keeps apart what several installations of tugg place
// under one account. Close calls the function.
func New(installation string, shell Shell, program []byte, close func() error) (*Engine, error) {
	if !engine.ValidID(installation) {
		return nil, fmt.Errorf("%q cannot be the name of an installation", installation)
	}
	sum := sha256.Sum256(program)
	return &Engine{
		shell: shell, close: close, name: installation, folder: "$HOME/.tugg/" + installation,
		program: program, sum: hex.EncodeToString(sum[:]), helper: site.Helper + hex.EncodeToString(sum[:]), have: map[string]bool{},
	}, nil
}

// Machines is New for steps that have a machine of their own. The program is the one that starts machines, and the
// account is that of the Mac's owner.
func Machines(installation string, shell Shell, program []byte, close func() error) (*Engine, error) {
	e, err := New(installation, shell, program, close)
	if err == nil {
		e.folder += site.Machines
	}
	return e, err
}

// Close ends the connection.
func (e *Engine) Close() error { return e.close() }

// A call is an operation that is going on.
type call struct {
	in      io.WriteCloser
	out     *bufio.Reader
	command *exec.Cmd
	said    *bytes.Buffer
	cancel  context.CancelFunc
	once    sync.Once
	end     error
}

const (
	noHelper     = "helper"  // the shell's answers when the program is not there
	nothingThere = "nothing" // and neither is anything else of this installation
	closingTime  = 5 * time.Second
)

// call starts an operation and reads the first answer, which says whether it can be done.
func (e *Engine) call(ctx context.Context, operation string, r site.Request) (*call, site.Answer, error) {
	for again := false; ; again = true {
		c, line, err := e.try(ctx, operation, r)
		if err != nil {
			return nil, site.Answer{}, err
		}
		var a site.Answer
		if strings.HasPrefix(line, "{") {
			if err := json.Unmarshal([]byte(line), &a); err != nil {
				return nil, a, errors.Join(err, c.finish())
			}
			if err := a.Err(); err != nil {
				c.finish()
				return nil, a, err
			}
			return c, a, nil
		}
		why := c.finish()
		switch line = strings.TrimSpace(line); {
		case line == nothingThere && (operation == site.List || operation == site.Weigh):
			return nil, a, nil
		case (line == noHelper || line == nothingThere) && !again:
			if err := e.bring(ctx); err != nil {
				return nil, a, err
			}
		case ctx.Err() != nil:
			return nil, a, ctx.Err()
		case why != nil:
			return nil, a, why
		default:
			return nil, a, fmt.Errorf("the Mac answers %.200q", line)
		}
	}
}

func (e *Engine) try(ctx context.Context, operation string, r site.Request) (*call, string, error) {
	ctx, cancel := context.WithCancel(ctx)
	c := &call{said: &bytes.Buffer{}, cancel: cancel}
	c.command = e.shell(ctx, fmt.Sprintf(`d="%s"; h="$d/%s"; %s && exec "$h" %s %s %s; [ -d "$d" ] && echo %s || echo %s`,
		e.folder, e.helper, e.whole(), site.Word, e.name, operation, noHelper, nothingThere))
	c.command.Stderr, c.command.WaitDelay = c.said, closingTime
	in, err := c.command.StdinPipe()
	if err != nil {
		cancel()
		return nil, "", err
	}
	out, err := c.command.StdoutPipe()
	if err != nil {
		cancel()
		return nil, "", err
	}
	if err := c.command.Start(); err != nil {
		cancel()
		return nil, "", err
	}
	c.in, c.out = in, bufio.NewReaderSize(out, 64<<10)
	if err := site.Write(in, r); err != nil && ctx.Err() != nil {
		return nil, "", errors.Join(ctx.Err(), c.finish())
	}
	line, _ := c.out.ReadString('\n') // without an answer, the end of the command says why
	if strings.HasPrefix(line, "{") {
		e.mu.Lock()
		e.checked = true
		e.mu.Unlock()
	}
	return c, line, nil
}

// whole is the condition under which the program $h is started. A power cut can damage it and ends
// the connection, so one check is enough for each.
func (e *Engine) whole() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.checked {
		return `[ -x "$h" ]`
	}
	return `[ -x "$h" ] && [ "$(shasum -a 256 < "$h" | cut -c 1-64)" = ` + e.sum + ` ]`
}

// finish ends the operation and says why it failed, if it did.
func (c *call) finish() error {
	c.once.Do(func() {
		c.in.Close()
		// What has said everything ends now. Something that does not is ended.
		slow := time.AfterFunc(closingTime, c.cancel)
		_, _ = io.Copy(io.Discard, c.out)
		err := c.command.Wait()
		slow.Stop()
		c.cancel()
		if text := strings.TrimSpace(c.said.String()); err != nil && text != "" {
			err = errors.New(text)
		}
		c.end = err
	})
	return c.end
}

// bring puts the program there. Only what has arrived completely gets its name.
func (e *Engine) bring(ctx context.Context) error {
	c := e.shell(ctx, fmt.Sprintf(`umask 077; d="%s"; mkdir -p "$d" && t="$d/.new-$$" && cat > "$t" && [ "$(shasum -a 256 < "$t" | cut -c 1-64)" = %s ] && chmod 700 "$t" && mv "$t" "$d/%s"`,
		e.folder, e.sum, e.helper))
	c.Stdin = bytes.NewReader(e.program)
	if text, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("bringing the runner to the Mac: %w: %.500s", err, strings.TrimSpace(string(text)))
	}
	return nil
}

// simple does an operation that is one question and one answer.
func (e *Engine) simple(ctx context.Context, operation string, r site.Request) (site.Answer, error) {
	c, a, err := e.call(ctx, operation, r)
	if c != nil {
		c.finish()
	}
	return a, err
}

// Describe says what the Mac has.
func (e *Engine) Describe(ctx context.Context) (engine.Machine, error) {
	a, err := e.simple(ctx, site.Describe, site.Request{})
	if err != nil {
		return engine.Machine{}, err
	}
	if a.Machine == nil {
		return engine.Machine{}, errors.New("the Mac does not describe itself")
	}
	return *a.Machine, nil
}

// Resolve finds macOS, or an Xcode, by its version. Nothing is fetched.
func (e *Engine) Resolve(ctx context.Context, image string) (engine.Image, error) {
	a, err := e.simple(ctx, site.Resolve, site.Request{Image: image})
	if err != nil {
		return engine.Image{}, err
	}
	if a.Image == nil {
		return engine.Image{}, errors.New("the Mac does not name its image")
	}
	return *a.Image, nil
}

// Import brings a program there. This connection does it once.
func (e *Engine) Import(ctx context.Context, environment, path string, program []byte) error {
	e.mu.Lock()
	have := e.have[environment]
	e.mu.Unlock()
	if have {
		return nil
	}
	sum := sha256.Sum256(program)
	c, a, err := e.call(ctx, site.Import, site.Request{Environment: environment, Path: path, Size: int64(len(program)), Sum: hex.EncodeToString(sum[:])})
	if err != nil {
		return err
	}
	if !a.There {
		if _, err := c.in.Write(program); err != nil {
			return errors.Join(err, c.finish())
		}
		line, err := c.out.ReadBytes('\n')
		if err != nil {
			return errors.Join(err, c.finish())
		}
		var done site.Answer
		if err := errors.Join(json.Unmarshal(line, &done), done.Err()); err != nil {
			c.finish()
			return err
		}
	}
	c.finish()
	e.mu.Lock()
	e.have[environment] = true
	e.mu.Unlock()
	return nil
}

func (e *Engine) forget(environment string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.have, environment)
}

// Talk runs a short command.
func (e *Engine) Talk(ctx context.Context, talk engine.Talk) (io.ReadWriteCloser, error) {
	c, _, err := e.call(ctx, site.Talk, site.Request{Talk: &talk})
	if errors.Is(err, engine.ErrUnknown) {
		e.forget(talk.Environment)
	}
	if err != nil {
		return nil, err
	}
	return &conversation{call: c, ctx: ctx}, nil
}

// A conversation is a short command as a connection.
type conversation struct {
	*call
	ctx context.Context
}

func (c *conversation) Write(b []byte) (int, error) { return c.in.Write(b) }

func (c *conversation) Read(b []byte) (int, error) {
	n, err := c.out.Read(b)
	if err == nil || n > 0 {
		return n, nil
	}
	if why := c.finish(); why != nil {
		if c.ctx.Err() != nil {
			why = c.ctx.Err()
		}
		return 0, why
	}
	return 0, err
}

// Close ends the command, if it has not ended.
func (c *conversation) Close() error {
	c.cancel()
	c.finish()
	return nil
}

// Begin starts an attempt.
func (e *Engine) Begin(ctx context.Context, attempt engine.Attempt) error {
	if attempt.Machine != "" {
		return fmt.Errorf("the attempt %s would get all rights over a Mac", attempt.ID)
	}
	_, err := e.simple(ctx, site.Begin, site.Request{Attempt: &attempt})
	return err
}

// Follow passes on a log. A position is one in the file that the Mac keeps.
func (e *Engine) Follow(ctx context.Context, attempt string, from engine.Position, each func(engine.Entry) error) error {
	var at int64
	if from != "" {
		var err error
		if at, err = strconv.ParseInt(string(from), 10, 64); err != nil {
			return fmt.Errorf("not a position in a log: %q", from)
		}
	}
	c, _, err := e.call(ctx, site.Follow, site.Request{ID: attempt, From: at})
	if err != nil {
		return err
	}
	var stopped error
	err = site.ReadLog(c.out, at, func(at int64, isError bool, text []byte) error {
		stopped = each(engine.Entry{Error: isError, Text: text, After: engine.Position(strconv.FormatInt(at, 10))})
		return stopped
	})
	c.cancel()
	why := c.finish()
	switch {
	case err == nil || stopped != nil:
		return stopped
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return errors.Join(err, why)
}

// OutOfMemory says that the memory limit has ended nothing that the runner has not seen.
func (e *Engine) OutOfMemory(ctx context.Context, attempt string) (bool, error) {
	_, err := e.simple(ctx, site.OutOfMemory, site.Request{ID: attempt})
	return false, err
}

// Measure says what an attempt uses now.
func (e *Engine) Measure(ctx context.Context, attempt string) (engine.Use, error) {
	a, err := e.simple(ctx, site.Measure, site.Request{ID: attempt})
	if err != nil {
		return engine.Use{}, err
	}
	if a.Use == nil {
		return engine.Use{}, errors.New("the Mac does not say what the attempt uses")
	}
	return *a.Use, nil
}

// Limit gives an attempt another limit of memory.
func (e *Engine) Limit(ctx context.Context, attempt string, memory engine.Memory) error {
	_, err := e.simple(ctx, site.Limit, site.Request{ID: attempt, Memory: memory})
	return err
}

// Keep makes an environment of what an attempt has left.
func (e *Engine) Keep(ctx context.Context, attempt, environment string) error {
	_, err := e.simple(ctx, site.Keep, site.Request{ID: attempt, Environment: environment})
	return err
}

// End ends an attempt by force.
func (e *Engine) End(ctx context.Context, attempt string) error {
	_, err := e.simple(ctx, site.End, site.Request{ID: attempt})
	return err
}

// List names everything of this installation under the account.
func (e *Engine) List(ctx context.Context) ([]engine.Item, error) {
	a, err := e.simple(ctx, site.List, site.Request{})
	return a.Items, err
}

// Weigh adds up the files of caches there and then. An environment has its size written down.
func (e *Engine) Weigh(ctx context.Context) ([]engine.Item, error) {
	a, err := e.simple(ctx, site.Weigh, site.Request{})
	return a.Items, err
}

// Remove deletes one of these.
func (e *Engine) Remove(ctx context.Context, item engine.Item) error {
	if item.Kind == engine.KindEnvironment {
		e.forget(item.ID)
	}
	_, err := e.simple(ctx, site.Remove, site.Request{Item: &item})
	return err
}

// Look says what Prepare would do.
func (e *Engine) Look(ctx context.Context) (site.Preparation, error) {
	a, err := e.simple(ctx, site.Look, site.Request{})
	if err == nil && a.Preparation == nil {
		err = errors.New("the Mac does not say what is there")
	}
	if err != nil {
		return site.Preparation{}, err
	}
	return *a.Preparation, nil
}

// Prepare makes the systems from which machines start, and says how it goes on. It can take an hour. If it breaks
// off, the next time goes on with what has come from Apple.
func (e *Engine) Prepare(ctx context.Context, say func(site.News)) error {
	c, _, err := e.call(ctx, site.Prepare, site.Request{})
	if err != nil {
		return err
	}
	for {
		line, err := c.out.ReadBytes('\n')
		var n site.News
		if err == nil {
			err = json.Unmarshal(line, &n)
		}
		switch {
		case err != nil:
			return cmp.Or(ctx.Err(), c.finish(), err)
		case n.Problem != "":
			return errors.Join(errors.New(n.Problem), c.finish())
		case n.Done:
			return c.finish()
		}
		say(n)
	}
}
