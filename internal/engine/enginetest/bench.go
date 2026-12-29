// Package enginetest holds what every engine has to do (docs/design/engines.md). The tests use
// the real runner, because an engine is good enough when the runner can rely on it.
package enginetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/runner"
)

const (
	runnerEnvironment = "runner"
	patience          = 90 * time.Second // for one attempt, on a busy machine
)

// A bench is a worker with an engine, ready for attempts.
type bench struct {
	engine  engine.Engine
	machine engine.Machine
	outside Outside
	system  string // of the programs, as Go names it
	probe   []byte
	count   atomic.Int64
}

func newBench(t *testing.T, e engine.Engine, outside Outside) *bench {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	m, err := e.Describe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := e.Describe(ctx); err != nil || again.ID != m.ID {
		t.Fatalf("the second time, the engine describes its machine as %+v, %v", again, err)
	}
	if outside.Alone && len(m.Images) == 0 {
		t.Fatal("no system has been prepared")
	}
	if m.ID == "" || m.Processors < 1 || m.Memory < 1<<30 || m.Architecture == "" {
		t.Fatalf("the engine describes its machine as %+v", m)
	}
	b := &bench{engine: e, machine: m, outside: outside, system: "linux"}
	if outside.Mac {
		b.system = "darwin"
	}
	b.probe = Build(t, b.system, m.Architecture, "./internal/engine/enginetest/probe")
	if err := e.Import(ctx, runnerEnvironment, runner.InImage, Build(t, b.system, m.Architecture, "./cmd/tugg-runner")); err != nil {
		t.Fatal(err)
	}
	return b
}

// parallel lets a test run together with others, where an engine runs several attempts at once.
func (b *bench) parallel(t *testing.T) {
	if !b.outside.Mac {
		t.Parallel()
	}
}

// Build builds a program of this module.
func Build(t *testing.T, system, architecture, name string) []byte {
	t.Helper()
	root, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "program")
	c := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", to, name)
	c.Dir = strings.TrimSpace(string(root))
	c.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+system, "GOARCH="+architecture)
	if text, err := c.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", name, err, text)
	}
	program, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	return program
}

// A trial is an attempt in a test.
type trial struct {
	*bench
	t        *testing.T
	id       string
	step     runner.Step
	from     engine.Source
	memory   engine.Memory
	offline  bool
	writable bool // the store
	files    map[string][]byte
	sent     int    // how many files the worker lacked
	path     string // of the runner that was sent
	caches   []engine.Mount
	// machineAt is where the attempt has the files of the machine, over which it has all rights then.
	machineAt string
	unsure    bool // the kernel did not tell the runner what the memory limit has ended
}

// try prepares an attempt that runs the probe in an image that has nothing else.
func (b *bench) try(t *testing.T, args ...string) *trial {
	c := &trial{
		bench: b, t: t, id: fmt.Sprintf("attempt-%d", b.count.Add(1)), memory: engine.Memory{Limit: 256 << 20},
		from: b.empty(),
		step: runner.Step{Command: append([]string{"./probe"}, args...), TimeLimit: time.Minute, LogLimit: 64 << 20},
	}
	c.files = map[string][]byte{}
	c.add("probe", b.probe, true)
	return c
}

// empty is what has nothing but the runner, or the system.
func (b *bench) empty() engine.Source {
	if b.outside.Alone {
		return engine.Source{Image: b.machine.Images[0]}
	}
	return engine.Source{Environment: runnerEnvironment}
}

func (c *trial) add(name string, content []byte, exec bool) {
	sum := sha256.Sum256(content)
	f := runner.File{Path: name, Sum: hex.EncodeToString(sum[:]), Size: int64(len(content)), Exec: exec}
	c.step.Files = append(c.step.Files, f)
	c.files[f.Sum] = content
}

func (c *trial) context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.t.Context(), patience)
}

func (c *trial) mounts(storeReadOnly bool) []engine.Mount {
	return append([]engine.Mount{
		{Volume: "store", Path: runner.Inside.Store, ReadOnly: storeReadOnly},
		{Volume: c.id, Path: runner.Inside.Attempt},
	}, c.caches...)
}

// begin sends the files and starts the attempt.
func (c *trial) begin(again ...string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	conn, err := c.engine.Talk(ctx, engine.Talk{Environment: runnerEnvironment, Command: []string{runner.InImage, "receive"}, Mounts: c.mounts(false)})
	if err != nil {
		c.t.Fatal(err)
	}
	defer conn.Close()
	got, err := runner.Deliver(conn, c.step, again, func(f runner.File) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(c.files[f.Sum])), nil
	})
	if err != nil {
		c.t.Fatal(err)
	}
	if rest, err := io.ReadAll(conn); err != nil || len(rest) > 0 {
		c.t.Fatalf("after receiving, the runner said %q, %v", rest, err)
	}
	c.sent = got.Files
	c.start(got.Program)
}

// start starts the attempt without sending anything.
func (c *trial) start(path string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	c.path = path
	attempt := c.attempt(path)
	// A coordinator that has lost the answer asks a second time.
	for range 2 {
		err := c.engine.Begin(ctx, attempt)
		for ; errors.Is(err, engine.ErrFull) && ctx.Err() == nil; err = c.engine.Begin(ctx, attempt) {
			time.Sleep(500 * time.Millisecond) // somebody else's, or one that has just ended
		}
		if err != nil {
			c.t.Fatal(err)
		}
	}
}

func (c *trial) attempt(path string) engine.Attempt {
	a := engine.Attempt{
		ID: c.id, From: c.from, Command: []string{path, "run"}, Mounts: c.mounts(!c.writable), Machine: c.machineAt,
		Memory: c.memory, Processors: []int{0}, Processes: 256, Network: !c.offline,
	}
	if c.machine.Processors > 1 {
		a.Processors = []int{0, 1}
	}
	return a
}

// log follows the attempt to its end.
func (c *trial) log() string {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	var all strings.Builder
	if err := c.engine.Follow(ctx, c.id, "", func(e engine.Entry) error { all.Write(e.Text); return nil }); err != nil {
		c.t.Fatalf("%v\nthe log so far:\n%s", err, all.String())
	}
	return all.String()
}

// ready waits until the probe says that it runs.
func (c *trial) ready() {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	ready := fmt.Errorf("ready")
	err := c.engine.Follow(ctx, c.id, "", func(e engine.Entry) error {
		if strings.Contains(string(e.Text), "ready") {
			return ready
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), ready.Error()) {
		c.t.Fatalf("the probe did not start: %v", err)
	}
}

// ending fetches what the runner recorded.
func (c *trial) ending() (*runner.Ending, *runner.Network, map[string]string) {
	c.t.Helper()
	report, outputs := c.report()
	return report.Ending, report.Network, outputs
}

// settled is the ending as tugg takes it. When memory is short, the kernel can end the runner as well.
// Then there is no record, and the engine is the one that knows.
func (c *trial) settled() *runner.Ending {
	c.t.Helper()
	end, _, _ := c.ending()
	if end != nil {
		return end
	}
	ctx, cancel := c.context()
	defer cancel()
	out, err := c.engine.OutOfMemory(ctx, c.id)
	if err != nil {
		c.t.Fatal(err)
	}
	if !out {
		c.t.Error("there is no record, and the engine does not know why")
	}
	return &runner.Ending{Exit: 137, Memory: 1}
}

func (c *trial) report() (runner.Report, map[string]string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	conn, err := c.engine.Talk(ctx, engine.Talk{Environment: runnerEnvironment, Command: []string{runner.InImage, "send"}, Mounts: c.mounts(false)})
	if err != nil {
		c.t.Fatal(err)
	}
	defer conn.Close()
	outputs := map[string]string{}
	report, err := runner.Collect(conn, func(f runner.File, r io.Reader) error {
		b, err := io.ReadAll(r)
		outputs[f.Path] = string(b)
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	if end := report.Ending; end != nil && end.Unsure {
		c.unsure = true
		out, err := c.engine.OutOfMemory(ctx, c.id)
		if err != nil {
			c.t.Fatal(err)
		}
		end.Settle(out)
	}
	return report, outputs
}

// run does all of it.
func (c *trial) run() (*runner.Ending, string) {
	c.t.Helper()
	c.begin()
	log := c.log()
	end, _, _ := c.ending()
	if end == nil {
		c.t.Fatalf("there is no record of the ending; the log:\n%s", log)
	}
	return end, log
}
