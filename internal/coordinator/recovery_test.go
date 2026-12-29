package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

// A pretended engine has one attempt, whose container and volume a test can put into any state.
type pretended struct {
	places runner.Places // for what the runner receives

	mu        sync.Mutex
	hang      bool   // Begin gets no answer
	missing   func() // Begin begins, the answer is lost, and this happens before the environment disappears
	container string // "", "created" or "ended"
	volume    runner.Report
	runs      int  // how often the command was started
	asked     int  // how often Begin was called
	memory    bool // whether a process ran out of it
}

func (p *pretended) Describe(context.Context) (engine.Machine, error) { return engine.Machine{}, nil }
func (p *pretended) Resolve(context.Context, string) (engine.Image, error) {
	return engine.Image{Name: "x@sha256:1"}, nil
}
func (p *pretended) Import(context.Context, string, string, []byte) error { return nil }
func (p *pretended) Keep(context.Context, string, string) error           { return nil }
func (p *pretended) End(context.Context, string) error                    { return nil }
func (p *pretended) OutOfMemory(context.Context, string) (bool, error)    { return p.memory, nil }
func (p *pretended) List(context.Context) ([]engine.Item, error)          { return nil, nil }
func (p *pretended) Weigh(context.Context) ([]engine.Item, error)         { return nil, nil }
func (p *pretended) Close() error                                         { return nil }
func (p *pretended) Load(context.Context) (load.Load, error)              { return load.Load{}, nil }
func (p *pretended) Measure(context.Context, string) (engine.Use, error)  { return engine.Use{}, nil }
func (p *pretended) Limit(context.Context, string, engine.Memory) error   { return nil }

func (p *pretended) Talk(_ context.Context, t engine.Talk) (io.ReadWriteCloser, error) {
	here, there := net.Pipe()
	go func() {
		defer there.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		switch t.Command[1] {
		case "send":
			_ = json.NewEncoder(there).Encode(p.volume)
			return
		case "speed":
			_, _ = io.WriteString(there, "50.5")
			return
		}
		if runner.Receive(p.places, there, there) == nil {
			p.volume.Delivered = true
		}
	}()
	return here, nil
}

func (p *pretended) Begin(ctx context.Context, _ engine.Attempt) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.asked++; p.missing != nil && p.asked == 1 {
		p.missing()
		return errors.New("the connection broke")
	} else if p.missing != nil && p.asked == 2 {
		return engine.ErrUnknown
	}
	if p.hang {
		p.mu.Unlock()
		<-ctx.Done()
		p.mu.Lock()
		return ctx.Err()
	}
	if p.container == "ended" {
		return nil
	}
	p.container = "ended"
	if p.volume.Delivered && p.volume.Network == nil {
		p.runs++
		p.volume.Network, p.volume.Ending = &runner.Network{}, &runner.Ending{}
	}
	return nil
}

func (p *pretended) Follow(_ context.Context, _ string, from engine.Position, each func(engine.Entry) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.container != "ended" {
		return engine.ErrUnknown
	}
	if from == "" {
		return each(engine.Entry{Text: []byte("a line\n"), After: "1:1"})
	}
	return nil
}

func (p *pretended) Remove(_ context.Context, item engine.Item) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch item.Kind {
	case engine.KindAttempt:
		if p.container == "starting" { // it was faster
			p.runs++
			p.volume.Network = &runner.Network{Packets: 1, First: "192.0.2.1"}
		}
		p.container = ""
	case engine.KindVolume:
		p.volume = runner.Report{}
	}
	return nil
}

// What the next coordinator finds after one was killed while it asked the engine to start an
// attempt (docs/design/attempts.md, "Order of work").
func TestWhatTheNextCoordinatorFinds(t *testing.T) {
	unused, used := &runner.Network{}, &runner.Network{Packets: 1, First: "192.0.2.1"}
	for name, c := range map[string]struct {
		container string
		volume    runner.Report
		state     api.State
		runs      int   // of the command, by the next coordinator
		attempt   int64 // that has the result, 0 if none has
		says      string
	}{
		"the engine was not asked":        {"", runner.Report{Delivered: true}, api.Succeeded, 1, 1, ""},
		"a container that is not started": {"created", runner.Report{Delivered: true}, api.Succeeded, 1, 1, ""},
		"it has ended":                    {"ended", runner.Report{Delivered: true, Network: used, Ending: &runner.Ending{Exit: 4}}, api.Failed, 0, 1, ""},
		"it has ended without a record":   {"ended", runner.Report{Delivered: true, Network: unused}, api.Succeeded, 1, 2, "runs again"},
		"the same after a packet":         {"ended", runner.Report{Delivered: true, Network: used}, api.Interrupted, 0, 0, "192.0.2.1"},
		"a container that is gone":        {"", runner.Report{Delivered: true, Network: unused}, api.Succeeded, 1, 2, "runs again"},
		"the same after its end":          {"", runner.Report{Delivered: true, Network: used, Ending: &runner.Ending{}}, api.Succeeded, 0, 1, "end of the log can be missing"},
		"it ended, but for the memory":    {"ended", runner.Report{Delivered: true, Network: unused, Ending: &runner.Ending{Unsure: true}}, api.Succeeded, 0, 1, ""},
		"the same without a container":    {"", runner.Report{Delivered: true, Network: used, Ending: &runner.Ending{Unsure: true, Network: *used}}, api.Interrupted, 0, 0, "192.0.2.1"},
		"nothing is left":                 {"", runner.Report{}, api.Interrupted, 0, 0, "nothing of the attempt is left"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := withWorker(t)
			p := &pretended{hang: true, places: runner.Places{Store: t.TempDir(), Attempt: t.TempDir()}}
			open := func() *Coordinator {
				k, err := Open(Options{
					Dir:     dir,
					Connect: func(context.Context, ledger.Worker) (Machine, error) { return p, nil },
					Runner:  func(string, string) ([]byte, error) { return []byte("a program"), nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				return k
			}
			k := open()
			task, err := k.Submit(ask("a"))
			if err != nil {
				t.Fatal(err)
			}
			begun := func() bool {
				all, err := k.ledger.Active("w")
				return err == nil && len(all) == 1 && all[0].State == ledger.Begun
			}
			eventually(t, "the attempt was begun", begun)
			if err := k.Close(); err != nil {
				t.Fatal(err)
			}

			p.mu.Lock()
			p.hang, p.container, p.volume = false, c.container, c.volume
			p.mu.Unlock()
			k = open()
			defer k.Close()
			end, said := outcome(t, k, task.ID)
			if end.State != c.state || p.runs != c.runs || !strings.Contains(said+end.Reason, c.says) {
				t.Errorf("the task ended as %s, after %d runs, with %q and %q", end.State, p.runs, said, end.Reason)
			}
			var attempt int64
			if done, err := k.ledger.Measured("/p", "run: true", "", 1); err != nil {
				t.Error(err)
			} else if len(done) > 0 {
				attempt = done[0].ID
			}
			if attempt != c.attempt {
				t.Errorf("the result is of attempt %d, want %d", attempt, c.attempt)
			}
			if left, err := k.ledger.Active("w"); err != nil || len(left) > 0 {
				t.Errorf("attempts that go on: %+v, %v", left, err)
			}
		})
	}
}

// The engine is asked to begin an attempt and does, but the connection breaks before it says so.
// When it is asked again, it lacks the environment. That does not mean that nothing has begun.
func TestAnEnvironmentThatDisappears(t *testing.T) {
	used := &runner.Network{Packets: 1, First: "192.0.2.1"}
	for name, c := range map[string]struct {
		missing func(p *pretended)
		state   api.State
		runs    int // of the command
		says    string
	}{
		"before it began": {func(p *pretended) {}, api.Succeeded, 1, "is made again"},
		"after its end": {func(p *pretended) {
			p.runs++
			p.container, p.volume.Network, p.volume.Ending = "ended", used, &runner.Ending{}
		}, api.Succeeded, 1, ""},
		"with the container": {func(p *pretended) {
			p.runs++
			p.volume.Network = used
		}, api.Interrupted, 1, "192.0.2.1"},
		"with everything": {func(p *pretended) {
			p.runs++
			p.volume = runner.Report{}
		}, api.Interrupted, 1, "nothing of the attempt is left"},
		"while it begins": {func(p *pretended) { p.container = "starting" }, api.Interrupted, 1, "192.0.2.1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &pretended{places: runner.Places{Store: t.TempDir(), Attempt: t.TempDir()}}
			p.missing = func() { c.missing(p) }
			k, err := Open(Options{
				Dir:     withWorker(t),
				Connect: func(context.Context, ledger.Worker) (Machine, error) { return p, nil },
				Runner:  func(string, string) ([]byte, error) { return []byte("a program"), nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer k.Close()
			task, err := k.Submit(ask("a"))
			if err != nil {
				t.Fatal(err)
			}
			end, said := outcome(t, k, task.ID)
			if end.State != c.state || p.runs != c.runs || !strings.Contains(said+end.Reason, c.says) {
				t.Errorf("the task ended as %s, after %d runs, with %q and %q", end.State, p.runs, said, end.Reason)
			}
		})
	}
}

// outcome waits for the end of a task.
func outcome(t *testing.T, k *Coordinator, task int64) (api.Task, string) {
	t.Helper()
	var said strings.Builder
	var end *api.Task
	ctx, cancel := context.WithTimeout(t.Context(), patient)
	defer cancel()
	if err := k.Events(ctx, task, func(e api.Event) error {
		said.Write(e.Text)
		end = e.Task
		return nil
	}); err != nil || end == nil {
		t.Fatalf("the task did not end: %v\n%s", err, said.String())
	}
	return *end, said.String()
}

// When a coordinator starts, steps from before have their memory, and one of them can make the environment
// that the tasks of the others miss. None of them waits for another one then. Which task comes first is
// left to chance, so this is tried several times.
func TestTheEnvironmentIsMadeDuringARestart(t *testing.T) {
	t.Parallel()
	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			h, dir := house{}, t.TempDir()
			one := h.add(t, "one", 8, 16)
			c := h.open(t, dir)
			defer func() { c.Close() }()
			added(t, c, api.NewWorker{Name: "one", Address: "one"})
			give := func(key string) int64 {
				t.Helper()
				r := ask(key)
				r.Environment.Install = []api.Install{{Run: "install"}}
				task, err := c.Submit(r)
				if err != nil {
					t.Fatal(err)
				}
				return task.ID
			}
			all := []int64{give("1")}
			eventually(t, "the environment is made", func() bool { return one.runs() == 1 })
			one.end()
			all = append(all, give("2"), give("3"))
			eventually(t, "three commands run", func() bool { return one.runs() == 3 })
			one.set(func() { one.items = nil })
			all = append(all, give("4"))
			eventually(t, "the environment is made again", func() bool { return one.runs() == 4 })

			c.Close()
			one.end()
			c = h.open(t, dir)
			eventually(t, "the last command runs", func() bool { return one.runs() == 1 })
			one.end()
			for _, id := range all {
				if end, said := outcome(t, c, id); end.State != api.Succeeded {
					t.Errorf("task %d ended as %+v: %s", id, end, said)
				}
			}
		})
	}
}

// The kernel of a worker does not tell the runner that a process ran out of memory, or it has
// ended the runner too. In both cases the engine knows.
func TestOutOfMemory(t *testing.T) {
	for name, volume := range map[string]runner.Report{
		"the runner does not know": {Delivered: true, Network: &runner.Network{}, Ending: &runner.Ending{Unsure: true}},
		"the runner was ended":     {Delivered: true, Network: &runner.Network{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &pretended{places: runner.Places{Store: t.TempDir(), Attempt: t.TempDir()}, memory: true}
			p.missing = func() { p.container, p.volume = "ended", volume }
			k, err := Open(Options{
				Dir:     withWorker(t),
				Connect: func(context.Context, ledger.Worker) (Machine, error) { return p, nil },
				Runner:  func(string, string) ([]byte, error) { return []byte("a program"), nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer k.Close()
			r := ask("a")
			r.Settings.Memory = 64 << 20
			task, err := k.Submit(r)
			if err != nil {
				t.Fatal(err)
			}
			if end, said := outcome(t, k, task.ID); end.State != api.Failed || !strings.Contains(end.Reason, "out of memory") {
				t.Errorf("the task ended as %s, with %q and %q", end.State, said, end.Reason)
			}
		})
	}
}
