package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/config"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

// A house is several machines, whose steps run for as long as a test wants.
type house map[string]*machine

type machine struct {
	places runner.Places

	mu      sync.Mutex
	is      engine.Machine
	load    load.Load
	away    error
	broken  bool                      // the connection, which the next use of it notices
	reports map[string]*runner.Report // of attempts, by their volume
	ended   map[string]chan struct{}
	items   []engine.Item // what is there from before
	removed []engine.Item
	weighed int
	offline bool          // it reaches no registry
	slow    time.Duration // until it has an image
	asked   int           // for an image
	taken   int           // how often somebody removes the image before an attempt begins
	missed  bool          // an attempt has not found it
	full    int           // how often it can start no more
	again   chan struct{} // if there is one, the image comes again when it is closed
	speed   float64
	paced   int              // how often that was measured
	hangs   bool             // instead of measuring it, or of weighing volumes
	bare    bool             // it runs no containers
	uses    map[string]int64 // the memory of attempts
	limits  map[string]engine.Memory
	most    int64    // what all limits together ever came to
	allowed []string // attempts that got all rights over the machine
	brings  []byte   // the only output of a step that runs here
	mac     *mac     // starts virtual machines
}

func (h house) add(t *testing.T, name string, processors int, gigabytes int64) *machine {
	m := &machine{
		places:  runner.Places{Store: t.TempDir(), Attempt: t.TempDir()},
		is:      engine.Machine{ID: "engine of " + name, Architecture: "arm64", Processors: processors, Memory: gigabytes << 30},
		load:    load.Load{Processors: processors, Idle: float64(processors), Available: gigabytes << 30},
		reports: map[string]*runner.Report{}, ended: map[string]chan struct{}{}, uses: map[string]int64{}, limits: map[string]engine.Memory{}, speed: 50.5,
	}
	h[name] = m
	return m
}

func (h house) open(t *testing.T, dir string) *Coordinator { return h.openWith(t, dir, "a program") }

func (h house) openWith(t *testing.T, dir, program string) *Coordinator {
	t.Helper()
	c, err := Open(Options{
		Dir: dir,
		Connect: func(_ context.Context, w ledger.Worker) (Machine, error) {
			m := h[w.Address]
			if w.HasMacs() {
				m = h[macsOf(w.Address)]
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			return m, m.away
		},
		Discover: func(_ context.Context, w *ledger.Worker) error {
			if h[w.Address] == nil {
				return errors.New("there is no such machine")
			}
			if h[w.Address].bare {
				return fmt.Errorf("%w: no Docker", ErrNoContainers)
			}
			w.Socket = "/a/socket"
			return nil
		},
		Virtual: func(_ context.Context, w ledger.Worker) (Virtual, error) {
			if err := h[w.Address].answer(); err != nil {
				return nil, err
			}
			return hosted{h[w.Address].mac}, nil
		},
		Runner: func(string, string) ([]byte, error) { return []byte(program), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (m *machine) set(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

func (m *machine) answer() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.away
}

func (m *machine) Describe(context.Context) (engine.Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.is, m.away
}

func (m *machine) Resolve(_ context.Context, name string) (engine.Image, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slow := m.slow; slow > 0 {
		m.mu.Unlock()
		time.Sleep(slow)
		m.mu.Lock()
	}
	if again := m.again; again != nil && m.missed {
		m.mu.Unlock()
		<-again
		m.mu.Lock()
	}
	if m.asked++; m.offline {
		return engine.Image{}, errors.New("403 Forbidden")
	}
	for _, one := range m.is.Images {
		if engine.Offers([]string{one}, name) {
			return engine.Image{Name: one}, m.away
		}
	}
	if len(m.is.Images) > 0 {
		return engine.Image{}, errors.Join(m.away, engine.ErrNoImage)
	}
	return engine.Image{Name: "x@sha256:1"}, m.away
}
func (m *machine) Import(context.Context, string, string, []byte) error { return m.answer() }
func (m *machine) End(context.Context, string) error                    { return m.answer() }
func (m *machine) OutOfMemory(context.Context, string) (bool, error)    { return false, m.answer() }
func (m *machine) Close() error                                         { return nil }
func (m *machine) Measure(_ context.Context, attempt string) (engine.Use, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ended[attempt] == nil {
		return engine.Use{}, errors.Join(m.away, engine.ErrUnknown)
	}
	return engine.Use{Processor: time.Duration(time.Now().UnixNano()), Memory: max(7, m.uses[attempt])}, m.away
}

func (m *machine) Limit(_ context.Context, attempt string, memory engine.Memory) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.away == nil && m.ended[attempt] == nil {
		return engine.ErrUnknown
	}
	if m.away == nil {
		m.limit(attempt, memory)
	}
	return m.away
}

func (m *machine) limit(attempt string, memory engine.Memory) {
	m.limits[attempt] = memory
	all := int64(0)
	for id, one := range m.limits {
		if m.reports[id].Ending == nil {
			all += one.Limit
		}
	}
	m.most = max(m.most, all)
}

func (m *machine) Keep(_ context.Context, _, environment string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if made := (engine.Item{Kind: engine.KindEnvironment, ID: environment}); !slices.Contains(m.items, made) {
		m.items = append(m.items, made)
	}
	return m.away
}

func (m *machine) Load(context.Context) (load.Load, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.broken {
		m.broken = false
		return load.Load{}, errors.New("the connection broke")
	}
	return m.load, m.away
}

func (m *machine) List(context.Context) ([]engine.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.items), m.away
}

func (m *machine) Weigh(context.Context) ([]engine.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.weighed++
	all := slices.DeleteFunc(slices.Clone(m.items), func(i engine.Item) bool { return i == prepared })
	for i := range all {
		if all[i].Kind == engine.KindVolume {
			all[i].Size = engine.Unweighed
		}
	}
	return all, m.away
}

func (m *machine) Remove(_ context.Context, item engine.Item) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = slices.DeleteFunc(m.items, func(i engine.Item) bool { return i.Kind == item.Kind && i.ID == item.ID })
	m.removed = append(m.removed, item)
	return m.away
}

func (m *machine) Talk(_ context.Context, t engine.Talk) (io.ReadWriteCloser, error) {
	if err := m.answer(); err != nil {
		return nil, err
	}
	here, there := net.Pipe()
	go func() {
		defer there.Close()
		m.mu.Lock()
		defer m.mu.Unlock()
		hang := func() {
			m.mu.Unlock()
			_, _ = there.Read(make([]byte, 1)) // until the other side gives up
			m.mu.Lock()
		}
		switch t.Command[1] {
		case "speed":
			if m.paced++; m.hangs {
				hang()
				return
			}
			fmt.Fprintln(there, m.speed)
		case "weigh":
			if m.hangs {
				hang()
				return
			}
			for i, path := range t.Command[2:] {
				at := slices.IndexFunc(m.items, func(one engine.Item) bool { return one.Kind == engine.KindVolume && one.ID == t.Mounts[i].Volume })
				if at < 0 || path != t.Mounts[i].Path || !t.Mounts[i].ReadOnly {
					return
				}
				fmt.Fprintln(there, m.items[at].Size)
			}
		case "send":
			report := m.reports[t.Mounts[0].Volume]
			if report == nil {
				report = &runner.Report{}
			}
			_ = json.NewEncoder(there).Encode(report)
			if report.Ending != nil && len(report.Ending.Outputs) > 0 {
				_, _ = there.Write(m.brings)
			}
		case "receive":
			if runner.Receive(m.places, there, there) == nil && m.reports[t.Mounts[0].Volume] == nil {
				m.reports[t.Mounts[0].Volume] = &runner.Report{Delivered: true}
			}
		}
	}()
	return here, nil
}

func (m *machine) Begin(_ context.Context, a engine.Attempt) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.taken > 0 {
		m.taken--
		m.missed = true
		return engine.ErrUnknown
	}
	if m.full > 0 {
		m.full--
		return engine.ErrFull
	}
	if m.ended[a.ID] == nil {
		if a.Machine != "" {
			m.allowed = append(m.allowed, a.ID)
		}
		m.ended[a.ID] = make(chan struct{})
		m.limit(a.ID, a.Memory)
		m.reports[a.ID].Network = &runner.Network{}
	}
	return m.away
}

func (m *machine) Follow(ctx context.Context, attempt string, _ engine.Position, _ func(engine.Entry) error) error {
	m.mu.Lock()
	ended := m.ended[attempt]
	m.mu.Unlock()
	if ended == nil {
		return errors.Join(m.answer(), engine.ErrUnknown)
	}
	for {
		select {
		case <-ended:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
			if err := m.answer(); err != nil {
				return err
			}
		}
	}
}

// end lets the attempts that run succeed.
func (m *machine) end() (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, ended := range m.ended {
		if m.reports[id].Ending == nil {
			m.reports[id].Ending = &runner.Ending{Usage: runner.Usage{Duration: time.Minute, Processor: 2 * time.Minute, Held: 1 << 30}}
			if m.brings != nil {
				sum := sha256.Sum256(m.brings)
				m.reports[id].Ending.Outputs = []runner.File{{Path: "out", Sum: hex.EncodeToString(sum[:]), Size: int64(len(m.brings))}}
			}
			close(ended)
			n++
		}
	}
	return n
}

func (m *machine) runs() (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.ended {
		if m.reports[id].Ending == nil {
			n++
		}
	}
	return n
}

// patient is how long a test waits before something counts as hanging. A disk that is slow at that
// moment can take many seconds for the records alone.
const patient = 2 * time.Minute

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for end := time.Now().Add(patient); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("it is not so that %s", what)
		}
	}
}

func submit(t *testing.T, c *Coordinator, key string, s api.Settings) int64 {
	t.Helper()
	r := ask(key)
	r.Settings = s
	task, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

func waitsFor(c *Coordinator, id int64) string {
	task, _ := c.ledger.Task(id)
	return task.Waits
}

func added(t *testing.T, c *Coordinator, w api.NewWorker) api.Worker {
	t.Helper()
	is, err := c.AddWorker(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// say writes what the owner says about the workers.
func say(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTasksOnSeveralWorkers(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	small, large := h.add(t, "small", 4, 8), h.add(t, "large", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "small", Address: "small"})
	say(t, dir, "[worker.large]\nlabels = [\"fast\"]")
	added(t, c, api.NewWorker{Name: "large", Address: "large"})

	// Two fit on the large one, one on the small one, and the fourth waits.
	need := api.Settings{Memory: 5 << 30, CPUs: 3}
	var tasks []int64
	for i, running := range [][2]int{{0, 1}, {0, 2}, {1, 2}} {
		tasks = append(tasks, submit(t, c, fmt.Sprint("t", i), need))
		eventually(t, fmt.Sprintf("%v run on the small and the large one", running), func() bool { return small.runs() == running[0] && large.runs() == running[1] })
	}
	fourth := submit(t, c, "fourth", need)
	state := func(id int64) api.Task {
		task, err := c.ledger.Task(id)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	eventually(t, "it says for what it waits", func() bool { return strings.Contains(state(fourth).Waits, "Waiting for other steps on ") })
	workers := c.Workers(t.Context(), true)
	if len(workers) != 2 || workers[0].Name != "large" || len(workers[0].Steps) != 2 || workers[0].Steps[0].Task != tasks[0] || workers[0].Steps[0].Now == nil ||
		workers[0].Steps[0].Memory != 5<<30 || workers[0].Load.Processors != 8 || len(workers[1].Steps) != 1 {
		t.Errorf("the workers are described as %+v", workers)
	}

	// The next coordinator finds the steps where they are, and the fourth still waits.
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.open(t, dir)
	time.Sleep(300 * time.Millisecond)
	if small.runs() != 1 || large.runs() != 2 {
		t.Errorf("after a restart, %d and %d run", small.runs(), large.runs())
	}
	if n := small.end(); n != 1 {
		t.Fatal(n)
	}
	eventually(t, "the fourth runs on the small one", func() bool { return small.runs() == 1 })
	if large.runs() != 2 {
		t.Error("something started on the large one")
	}
	small.end()
	large.end()
	for _, id := range append(tasks, fourth) {
		if end, said := outcome(t, c, id); end.State != api.Succeeded || end.Waits != "" {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}
	// By a label, one gets the worker that it would not have got.
	submit(t, c, "a", api.Settings{On: []string{"small", "arm64"}, Memory: 1 << 30, CPUs: 1})
	eventually(t, "it runs on the small one", func() bool { return small.runs() == 1 })
	submit(t, c, "b", api.Settings{On: []string{"fast"}, Memory: 1 << 30, CPUs: 1})
	eventually(t, "it runs on the large one", func() bool { return large.runs() == 1 })
	small.end()
	large.end()
}

// A coordinator that stops leaves its workers as they are. If it looked to a task as if its worker
// had been removed, a moment before the task learns of the stop, its attempt would count as lost
// and its command would run a second time.
func TestStoppingRemovesNoWorker(t *testing.T) {
	t.Parallel()
	h := house{}
	h.add(t, "one", 8, 16)
	c := h.open(t, t.TempDir())
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	w := c.worker("one")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if w.gone.Err() != nil {
		t.Errorf("the worker is gone: %v", context.Cause(w.gone))
	}
}

// When a coordinator stops, one task learns of it before another. What the first one leaves is
// not for the second one: the step of the first goes on there.
func TestStoppingMakesNoRoom(t *testing.T) {
	t.Parallel()
	h := house{}
	h.add(t, "one", 8, 16)
	c := h.open(t, t.TempDir())
	defer c.Close()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	w := c.worker("one")
	first, second := &claim{wants: w}, &task{c: c, ctx: t.Context(), request: ask("a")} // which is not told
	all := need{memory: w.memory(), processors: 1}
	if err := w.room.claim(t.Context(), first, all, time.Minute, func() {}); err != nil {
		t.Fatal(err)
	}
	c.stop(errClosed)
	w.room.release(first)
	if err := second.claim(plan{worker: w, claim: &claim{wants: w}, name: "run: true"}, all, time.Minute); !errors.Is(err, errClosed) || !errors.Is(second.cause(), errClosed) {
		t.Errorf("the other gets the room: %v", err)
	}
}

// Several commands share the memory of a worker, and each can use what the others do not need. All that
// they can use together is never more than there is, whatever happens to the connection.
func TestMemoryIsLent(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	// limits are those of the steps that run, by their number, in GB.
	limits := func() map[int]float64 {
		one.mu.Lock()
		defer one.mu.Unlock()
		all := map[int]float64{}
		for id, limit := range one.limits {
			if one.reports[id].Ending == nil {
				var n int
				fmt.Sscanf(id, "a%d", &n)
				all[n] = float64(limit.Limit) / gb
				declares := n == 3
				if limit.Swap == 0 != declares || limit.Hidden == declares {
					t.Errorf("number %d has %+v", n, limit)
				}
			}
		}
		return all
	}
	are := func(what string, want map[int]float64) {
		t.Helper()
		var have map[int]float64
		for end := time.Now().Add(patient); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if have = limits(); maps.EqualFunc(have, want, func(a, b float64) bool { return a-b < 0.1 && b-a < 0.1 }) {
				return
			}
		}
		t.Fatalf("%s: they have %v, not %v", what, have, want)
	}
	use := func(n int, memory float64) {
		one.set(func() { one.uses[fmt.Sprint("a", n)] = int64(memory * gb) })
	}
	submit(t, c, "1", api.Settings{})
	are("alone", map[int]float64{1: 12})
	submit(t, c, "2", api.Settings{})
	are("two", map[int]float64{1: 6, 2: 6})
	use(1, 5.75)
	are("the first needs more", map[int]float64{1: 8.5, 2: 3.5})
	submit(t, c, "3", api.Settings{Memory: 2 * gb})
	are("one that declares it", map[int]float64{1: 7.5, 2: 2.5, 3: 2})
	use(1, 8.6)
	are("the first needs most of it", map[int]float64{1: 8.93, 2: 1.07, 3: 2})

	// Now there is no room for a fourth, and those that run keep what they have.
	fourth := submit(t, c, "4", api.Settings{})
	eventually(t, "the fourth waits", func() bool {
		task, err := c.ledger.Task(fourth)
		return err == nil && task.Waits == "Waiting for other steps on one."
	})
	// While the worker does not answer, nothing changes. The next coordinator goes on from there.
	one.set(func() { one.away = errors.New("asleep") })
	use(1, 1)
	time.Sleep(divideEvery + time.Second/2)
	are("the worker is away", map[int]float64{1: 8.93, 2: 1.07, 3: 2})
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.open(t, dir)
	one.set(func() { one.away = nil })
	are("after a restart, with a fourth", map[int]float64{1: 3.5, 2: 3.25, 3: 2, 4: 3.25})
	one.mu.Lock()
	if one.most > 12*gb {
		t.Errorf("together, they had %.2f GB", float64(one.most)/gb)
	}
	one.mu.Unlock()
	for range 4 {
		eventually(t, "one ends", func() bool { return one.end() > 0 || len(c.Workers(t.Context(), false)[0].Steps) == 0 })
	}
	eventually(t, "all have ended", func() bool { one.end(); return len(c.Workers(t.Context(), false)[0].Steps) == 0 })
}

func TestAWorkerThatIsBusyOrAway(t *testing.T) {
	t.Parallel()
	h := house{}
	one, other := h.add(t, "one", 8, 16), h.add(t, "other", 8, 16)
	c := h.open(t, t.TempDir())
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	added(t, c, api.NewWorker{Name: "other", Address: "other"})
	small := api.Settings{Memory: 1 << 30, CPUs: 2}

	// Nobody has looked at them for a while, and meanwhile one has become busy and the other has gone.
	forget := func() {
		for _, w := range c.list() {
			w.state.Lock()
			w.looked = time.Time{}
			w.state.Unlock()
		}
	}
	one.set(func() { one.load.Idle = 0.2 })
	other.set(func() { other.away = errors.New("nobody is there") })
	forget()
	first := submit(t, c, "a", small)
	eventually(t, "it waits for the busy one", func() bool {
		task, err := c.ledger.Task(first)
		return err == nil && task.Waits == "Waiting for one, which is busy with other programs."
	})
	one.set(func() { one.away = errors.New("asleep") })
	forget()
	eventually(t, "it says that both are away", func() bool {
		task, err := c.ledger.Task(first)
		return err == nil && strings.Contains(task.Waits, "one does not answer: asleep") && strings.Contains(task.Waits, "other does not answer: nobody is there")
	})
	if away := c.Workers(t.Context(), false); away[0].AwaySince.IsZero() || away[0].Problem != "asleep" {
		t.Errorf("the first one is described as %+v", away[0])
	}
	other.set(func() { other.away = nil })
	eventually(t, "it runs on the one that is back", func() bool { return other.runs() == 1 })
	other.end()
	if end, said := outcome(t, c, first); end.State != api.Succeeded || end.Worker != "other" || !strings.Contains(said, "It runs on other.") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	// A connection that broke unnoticed does not make a machine one that is away.
	other.set(func() { other.broken = true })
	forget()
	if all := c.Workers(t.Context(), true); !all[1].AwaySince.IsZero() || all[1].Load.Processors != 8 || other.broken {
		t.Errorf("after its connection broke, it is described as %+v", all[1])
	}
	// Without memory, a step does not start, however many processors are idle.
	one.set(func() { one.away, one.load = nil, load.Load{Processors: 8, Idle: 8, Available: 100 << 20} })
	other.set(func() { other.away = errors.New("nobody is there") })
	forget()
	second := submit(t, c, "b", small)
	eventually(t, "it waits for memory", func() bool {
		task, err := c.ledger.Task(second)
		return err == nil && strings.Contains(task.Waits, "busy with other programs")
	})
	if err := c.Cancel(second); err != nil {
		t.Fatal(err)
	}
	if end, _ := outcome(t, c, second); end.State != api.Canceled || one.runs() != 0 {
		t.Errorf("it ended as %+v", end)
	}
}

// The owner says that a machine will not come back. What may have used the network there is not
// run again by itself. The rest goes elsewhere.
func TestAWorkerThatIsLost(t *testing.T) {
	t.Parallel()
	h := house{}
	one, other := h.add(t, "one", 8, 16), h.add(t, "other", 8, 16)
	c := h.open(t, t.TempDir())
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	need := api.Settings{Memory: 4 << 30, CPUs: 2}
	unknown := submit(t, c, "a", need)
	need.Repeatable = true
	repeatable := submit(t, c, "b", need)
	eventually(t, "both run", func() bool { return one.runs() == 2 })
	need.Memory = 5 << 30
	waits := submit(t, c, "c", need)
	eventually(t, "the third waits", func() bool { task, err := c.ledger.Task(waits); return err == nil && task.Waits != "" })
	added(t, c, api.NewWorker{Name: "other", Address: "other"})
	eventually(t, "the third runs on the new one", func() bool { return other.runs() == 1 })

	if err := c.RemoveWorker(t.Context(), "one", false); err == nil || !strings.Contains(err.Error(), "runs a step") {
		t.Errorf("a worker with steps was removed: %v", err)
	}
	if err := c.RemoveWorker(t.Context(), "one", true); err == nil || !strings.Contains(err.Error(), "without --lost") {
		t.Errorf("a worker that answers was given up: %v", err)
	}
	one.set(func() { one.away = errors.New("broken") })
	eventually(t, "it is noticed", func() bool { return !c.describe(c.worker("one")).AwaySince.IsZero() })
	if err := c.RemoveWorker(t.Context(), "one", true); err != nil {
		t.Fatal(err)
	}
	if end, said := outcome(t, c, unknown); end.State != api.Interrupted || !strings.Contains(end.Reason, "its worker was removed") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	eventually(t, "the other one runs again", func() bool { return other.runs() == 2 })
	other.end()
	if end, said := outcome(t, c, repeatable); end.State != api.Succeeded || end.Worker != "other" || strings.Count(said, "runs again") != 1 {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	if len(c.list()) != 1 {
		t.Error("it is still a worker")
	}

	// It comes back all the same. What was left there goes when it is added again.
	old := []engine.Item{{Kind: engine.KindVolume, ID: "cache-1"}, {Kind: engine.KindAttempt, ID: "a1", Running: true}}
	one.set(func() { one.away, one.items, one.removed = nil, slices.Clone(old), nil })
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	if !slices.Equal(one.removed, []engine.Item{old[1], old[0]}) {
		t.Errorf("what it removed is %+v", one.removed)
	}
}

func TestAddWorker(t *testing.T) {
	t.Parallel()
	h := house{}
	one := h.add(t, "one", 8, 16)
	h.add(t, "same", 8, 16).is.ID = one.is.ID
	full := h.add(t, "full", 4, 8)
	full.load.Available = 100 << 20
	mac := h.add(t, "mac", 8, 16)
	mac.load.Available = 0 // not known there
	dir := t.TempDir()
	c := h.open(t, dir)
	defer c.Close()
	one.load.Available = 10 << 30
	w := added(t, c, api.NewWorker{Name: "one", Address: "one"})
	if w.Processors != 7 || w.Memory != (10<<30)/10*9 || w.Speed != 50.5 || w.Architecture != "arm64" || w.HasMemory != 16<<30 {
		t.Errorf("it was added as %+v", w)
	}
	if w := added(t, c, api.NewWorker{Name: "mac", Address: "mac"}); w.Memory != 12<<30 {
		t.Errorf("it was added as %+v", w)
	}
	for name, one := range map[string]struct {
		w     api.NewWorker
		owner string
		says  string
	}{
		"the same machine":        {api.NewWorker{Name: "other", Address: "same"}, "", "is the same machine as the worker one"},
		"the same name":           {api.NewWorker{Name: "one", Address: "mac"}, "", "is the name of the worker at one"},
		"more memory than it has": {api.NewWorker{Name: "full", Address: "full"}, "[worker.full]\nmemory = \"9GB\"", "4 processors and 8 GB"},
		"more processors":         {api.NewWorker{Name: "full", Address: "full"}, "[worker.full]\ncpus = 5\nmemory = \"1GB\"", "4 processors and 8 GB"},
		"without memory":          {api.NewWorker{Name: "full", Address: "full"}, "", config.FileName + " can say"},
		"no such machine":         {api.NewWorker{Name: "x", Address: "x"}, "", "no such machine"},
		"a config that is wrong":  {api.NewWorker{Name: "full", Address: "full"}, "x", config.FileName + ": toml: line 1"},
		"a name like an option":   {api.NewWorker{Name: "-x", Address: "full"}, "", `"-x"`},
	} {
		say(t, dir, one.owner)
		if _, err := c.AddWorker(t.Context(), one.w); err == nil || !strings.Contains(err.Error(), one.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left := c.list(); len(left) != 2 {
		t.Errorf("there are %d workers", len(left))
	}
	// What its owner says holds from the beginning, and what tugg uses without that is worked out anew each time.
	say(t, dir, "[worker.full]\nmemory = \"1GB\"\ncpus = 4\nlabels = [\"new\", \"fast\"]")
	if w := added(t, c, api.NewWorker{Name: "full", Address: "full"}); w.Processors != 4 || w.Memory != 1<<30 || !slices.Equal(w.Labels, []string{"new", "fast"}) {
		t.Errorf("it was added as %+v", w)
	}
	one.set(func() { one.load.Available = 16 << 30 })
	if w := added(t, c, api.NewWorker{Name: "one", Address: "one"}); w.Processors != 7 || w.Memory != 12<<30 || w.Labels != nil {
		t.Errorf("it was added again as %+v", w)
	}
	if err := c.RemoveWorker(t.Context(), "one", false); err != nil {
		t.Error(err)
	}
	if err := c.RemoveWorker(t.Context(), "one", false); err == nil {
		t.Error("it was removed twice")
	}
}

// What two versions of the runner measure cannot be compared.
func TestSpeedAfterAnUpgrade(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	say(t, dir, "[worker.one]\nlabels = [\"home\"]\nmemory = \"3GB\"")
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	is := func(program string, speed float64, measured int) {
		t.Helper()
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		c = h.openWith(t, dir, program)
		c.Workers(t.Context(), true)
		w := c.Workers(t.Context(), true)[0]
		if w.Speed != speed || one.paced != measured || !slices.Equal(w.Labels, []string{"home"}) || w.Memory != 3<<30 {
			t.Errorf("with %s, it was measured %d times and is %+v", program, one.paced, w)
		}
	}
	one.set(func() { one.speed = 70 })
	is("a program", 50.5, 1)
	is("another program", 70, 2)
	is("another program", 70, 2)
	// A machine on which that hangs does not keep the coordinator from stopping.
	one.set(func() { one.hangs = true })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.openWith(t, dir, "a third program")
	submit(t, c, "a", api.Settings{})
	eventually(t, "it is measured", func() bool { one.mu.Lock(); defer one.mu.Unlock(); return one.paced == 3 })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPick(t *testing.T) {
	h := house{}
	c := h.open(t, t.TempDir())
	defer c.Close()
	idle := load.Load{Processors: 8, Idle: 8, Available: 16 << 30}
	type is struct {
		prepare, run time.Duration
		warm         bool
		running      time.Duration // for so long, a step takes all of it
		load         load.Load
		problem      error
		unknown      bool
		before       time.Duration // the task came, the machine was looked at
		used         int64         // memory
		guessed      bool
		beside       string // the machine it is on
	}
	const m = time.Minute
	for name, c1 := range map[string]struct {
		all    map[string]is
		waited time.Duration
		want   string
	}{
		"the fastest":                          {map[string]is{"a": {run: 5 * m, load: idle}, "b": {run: 2 * m, load: idle}}, 0, "b"},
		"one that is prepared":                 {map[string]is{"a": {run: 5 * m, load: idle}, "b": {run: 2 * m, prepare: 4 * m, load: idle}}, 0, "a"},
		"waiting costs less":                   {map[string]is{"a": {run: 9 * m, load: idle}, "b": {run: 2 * m, running: m, load: idle}}, 0, "Waiting for other steps on b."},
		"waiting costs more":                   {map[string]is{"a": {run: 5 * m, load: idle}, "b": {run: 2 * m, running: 9 * m, load: idle}}, 0, "a"},
		"waiting because of a guess":           {map[string]is{"a": {run: 9 * m, guessed: true, load: idle}, "b": {run: 2 * m, guessed: true, running: m, load: idle}}, 0, "a"},
		"close, and warm":                      {map[string]is{"a": {run: 100 * m, load: idle}, "b": {run: 105 * m, warm: true, load: idle}}, 0, "b"},
		"close, and with more memory":          {map[string]is{"a": {run: 100 * m, used: 1 << 30, load: idle}, "b": {run: 105 * m, load: idle}}, 0, "b"},
		"not close, although warm":             {map[string]is{"a": {run: 100 * m, load: idle}, "b": {run: 120 * m, warm: true, load: idle}}, 0, "a"},
		"the other one is busy":                {map[string]is{"a": {run: 2 * m, load: load.Load{Processors: 8, Idle: 0.2}}, "b": {run: 2*m + 20*time.Second, load: idle}}, 0, "b"},
		"busy, but much faster":                {map[string]is{"a": {run: 2 * m, load: load.Load{Processors: 8, Idle: 0.2}}, "b": {run: 9 * m, load: idle}}, 0, "Waiting for a, which is busy with other programs."},
		"half busy, so half as fast":           {map[string]is{"a": {run: 5 * m, load: load.Load{Processors: 8, Idle: 1}}, "b": {run: 8 * m, load: idle}}, 0, "b"},
		"half busy, and still faster":          {map[string]is{"a": {run: 5 * m, load: load.Load{Processors: 8, Idle: 1}}, "b": {run: 15 * m, load: idle}}, 0, "a"},
		"always busy":                          {map[string]is{"a": {run: 2 * m, load: load.Load{Processors: 8, Idle: 0.2}}}, busyPatience, "a"},
		"never memory":                         {map[string]is{"a": {run: 2 * m, load: load.Load{Processors: 8, Idle: 8, Available: 1}}}, busyPatience, "Waiting for a, which is busy with other programs."},
		"nothing is known of one":              {map[string]is{"a": {run: 2 * m, unknown: true}, "b": {run: 9 * m, load: idle}}, 0, ""},
		"nothing is known of one, for seconds": {map[string]is{"a": {run: 2 * m, unknown: true}, "b": {run: 9 * m, load: idle}}, lookPatience, "b"},
		"it was looked at just before":         {map[string]is{"a": {run: 2 * m, load: idle, before: lookEvery - time.Second}, "b": {run: 9 * m, load: idle}}, 0, "a"},
		"it was looked at before that":         {map[string]is{"a": {run: 2 * m, load: idle, before: lookEvery + time.Second}, "b": {run: 9 * m, load: idle}}, 0, ""},
		"and does not answer again so soon":    {map[string]is{"a": {run: 2 * m, load: idle, before: lookEvery + time.Second}, "b": {run: 9 * m, load: idle}}, lookPatience, "a"},
		"one was away before that":             {map[string]is{"a": {run: 2 * m, problem: errors.New("x"), before: lookEvery + time.Second}, "b": {run: 9 * m, load: idle}}, 0, "b"},
		"one is away":                          {map[string]is{"a": {run: 2 * m, problem: errors.New("x")}, "b": {run: 9 * m, load: idle}}, 0, "b"},
		"all are away":                         {map[string]is{"a": {problem: errors.New("x")}, "b": {unknown: true}}, lookPatience, "a does not answer: x; b has not answered yet. The task waits."},
		"one that is several workers is away":  {map[string]is{"a": {unknown: true}, "a#01": {unknown: true, beside: "a"}, "a#02": {unknown: true, beside: "a"}}, lookPatience, "a has not answered yet. The task waits."},
	} {
		var options []option
		for _, at := range slices.Sorted(maps.Keys(c1.all)) {
			one := c1.all[at]
			w := newWorker(c, ledger.Worker{Name: at, Beside: one.beside, UsualProcessors: 8, UsualMemory: 16 << 30})
			w.load, w.unseen, w.looked = one.load, one.problem, time.Now()
			if one.before > 0 {
				w.looked = w.looked.Add(-c1.waited - one.before)
			}
			if one.unknown {
				w.looked = time.Time{}
			}
			if one.running > 0 {
				w.room.occupy(&claim{wants: w}, need{memory: 16 << 30}, one.running, 16<<30, false)
			}
			if one.used > 0 {
				w.room.occupy(&claim{wants: w}, need{memory: one.used}, m, one.used, false)
			}
			options = append(options, option{w: w, need: need{memory: 1 << 30, processors: 2}, prepare: one.prepare, effort: effort{work: 2 * one.run.Seconds(), processors: 2}, warm: one.warm, guessed: one.guessed})
		}
		mine := &claim{}
		got, why := c.pick(mine, options, c1.waited)
		if got != nil {
			why = got.Name
		}
		if why != c1.want {
			t.Errorf("%s: got %q, want %q", name, why, c1.want)
		}
	}
}

func TestOptions(t *testing.T) {
	h := house{}
	c := h.open(t, t.TempDir())
	defer c.Close()
	for _, w := range []ledger.Worker{
		{Name: "fast", Speed: 100, UsualProcessors: 8, UsualMemory: 16 << 30, Architecture: "arm64"},
		{Name: "slow", Speed: 25, UsualProcessors: 2, UsualMemory: 4 << 30, Architecture: "amd64", Said: ledger.Said{Labels: []string{"home"}}},
	} {
		c.workers[w.Name] = newWorker(c, w)
	}
	r := ask("a")
	r.Environment.Install = []api.Install{{Run: "first"}, {Run: "second"}}
	record, _, err := c.ledger.NewTask(r)
	if err != nil {
		t.Fatal(err)
	}
	one := &task{c: c, record: record, request: r}
	get := func() map[string]option {
		t.Helper()
		all, err := one.options()
		if err != nil {
			t.Fatal(err)
		}
		by := map[string]option{}
		for _, o := range all {
			by[o.w.Name] = o
		}
		return by
	}
	takes := func(o option) time.Duration { return o.effort.on(o.w, load.Load{}).Round(time.Millisecond) }
	ran := func(worker, name string, took time.Duration, processors float64, held int64) {
		t.Helper()
		a, err := c.ledger.NewAttempt(ledger.Attempt{Task: record.ID, Project: r.Project, Name: name, Worker: worker}, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ledger.EndAttempt(a.ID, ledger.Done, &runner.Ending{Usage: runner.Usage{Duration: took, Processor: time.Duration(float64(took) * processors), Held: held}}); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing is known but how strong they are, and everything has to be installed.
	if o := get(); takes(o["fast"]) != usualRun || takes(o["slow"]) != 16*usualRun || o["fast"].prepare != 2*usualInstall || o["fast"].warm || o["fast"].need != (need{memory: usualMemory, processors: 1}) {
		t.Errorf("without a measurement: %+v", o)
	}
	// What one has measured says something about the other: a quarter of the speed, and half of
	// the processors that the step kept busy.
	ran("fast", "run: true", 10*time.Second, 4, 1<<30)
	ran("fast", "install: first", 8*time.Second, 1, 1<<20)
	stages := one.stages("x@sha256:1", "arm64")
	for _, err := range []error{
		c.ledger.SetImage("x", "arm64", ledger.Image{Pinned: "x@sha256:1"}), c.ledger.SetImage("x", "amd64", ledger.Image{Pinned: "x@sha256:1"}),
		c.ledger.Use("fast", []engine.Item{{Kind: engine.KindEnvironment, ID: stages[1].id.Short()}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	o := get()
	if f, s := o["fast"], o["slow"]; !f.warm || s.warm || takes(f) != 10*time.Second || takes(s) != 80*time.Second || f.prepare != usualInstall || s.prepare != 32*time.Second+usualInstall {
		t.Errorf("with a measurement: %+v", o)
	}
	if f, s := o["fast"].need, o["slow"].need; f.memory < 1<<30 || f.memory > 13<<30/10 || f.processors != 4 || s != f {
		t.Errorf("with a measurement, they need %+v and %+v", f, s)
	}
	// A step that needs more than one worker has goes to the one that has it.
	ran("fast", "run: true", 10*time.Second, 4, 8<<30)
	if o := get(); len(o) != 1 || o["fast"].w == nil {
		t.Errorf("with much memory: %+v", o)
	}
	// So does one that has run out of all that another one gives.
	one.request.Command = "large"
	if o := get(); len(o) != 2 {
		t.Errorf("a command that never ran has %+v", o)
	}
	a, err := c.ledger.NewAttempt(ledger.Attempt{Task: record.ID, Project: r.Project, Name: "run: large", Worker: "slow", Memory: 4 << 30}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ledger.EndAttempt(a.ID, ledger.Done, &runner.Ending{Memory: 1}); err != nil {
		t.Fatal(err)
	}
	if o := get(); len(o) != 1 || o["fast"].need.memory < 4<<30 {
		t.Errorf("after it ran out of memory: %+v", o)
	}
	// One that never ran does not go where it gets less than usual.
	one.request.Command = "new"
	give([]*worker{c.workers["slow"]}, ledger.Said{Memory: 1 << 29})
	if o := get(); len(o) != 1 || o["fast"].w == nil {
		t.Errorf("with a worker that has little memory: %+v", o)
	}
	give([]*worker{c.workers["slow"]}, ledger.Said{Labels: []string{"home"}})
	one.request.Settings.On = []string{"home", "amd64"}
	if o := get(); len(o) != 1 || o["slow"].w == nil {
		t.Errorf("with labels: %+v", o)
	}
	one.request.Settings.Memory = 5 << 30
	if _, err := one.options(); err == nil || !strings.Contains(err.Error(), "slow can give it 4 GB") {
		t.Errorf("with more memory than there is: %v", err)
	}
	one.request.Settings.On = []string{"home", "arm64"}
	if _, err := one.options(); err == nil || !strings.Contains(err.Error(), "labeled home and arm64; there are fast (arm64), slow (amd64, home)") {
		t.Errorf("with labels that no worker has: %v", err)
	}
}

// What a command takes is learned from its runs on all machines. How long that lasts on one of them
// follows from the machine.
func TestEffort(t *testing.T) {
	const s = time.Second
	type run struct {
		worker          string
		took, processor time.Duration
		network         bool
	}
	fast, slow := ledger.Worker{Name: "fast", Speed: 100, UsualProcessors: 8}, ledger.Worker{Name: "slow", Speed: 25, UsualProcessors: 2}
	for name, c1 := range map[string]struct {
		runs       []run
		cpus       int
		fast, slow time.Duration
	}{
		"it computes with one processor":      {[]run{{"fast", 10 * s, 10 * s, false}}, 0, 10 * s, 40 * s},
		"with more than the other one has":    {[]run{{"fast", 10 * s, 40 * s, false}}, 0, 10 * s, 80 * s},
		"it only waits":                       {[]run{{"fast", 10 * s, 0, false}}, 0, 10 * s, 10 * s},
		"it waits and computes":               {[]run{{"fast", 10 * s, 2 * s, false}}, 0, 10 * s, 16 * s},
		"for a moment":                        {[]run{{"fast", s / 100, s / 100, false}}, 0, s, s},
		"it may use fewer processors now":     {[]run{{"fast", 10 * s, 40 * s, false}}, 1, 40 * s, 160 * s},
		"the first run fills the caches":      {[]run{{"fast", 90 * s, 90 * s, false}, {"fast", 4 * s, 4 * s, false}}, 0, 4 * s, 360 * s},
		"wherever it was the first":           {[]run{{"slow", 80 * s, 80 * s, false}, {"slow", 8 * s, 8 * s, false}}, 0, 20 * s, 8 * s},
		"once, the machine was busy":          {[]run{{"fast", 9 * s, 9 * s, false}, {"fast", 8 * s, 16 * s, false}, {"fast", 4 * s, 16 * s, false}, {"fast", 4 * s, 16 * s, false}}, 0, 4 * s, 36 * s},
		"the runs of both count":              {[]run{{"fast", 9 * s, 9 * s, false}, {"slow", 9 * s, 9 * s, false}, {"slow", 8 * s, 8 * s, false}}, 0, 2 * s, 8 * s},
		"the network of one is slow":          {[]run{{"slow", 90 * s, 0, true}, {"fast", 5 * s, 0, true}}, 0, 5 * s, 90 * s},
		"one was removed, with another speed": {[]run{{"gone", 10 * s, 10 * s, false}}, 0, 10 * s, 10 * s},
	} {
		h := house{}
		c := h.open(t, t.TempDir())
		c.workers["fast"], c.workers["slow"] = newWorker(c, fast), newWorker(c, slow)
		r := ask("a")
		r.Settings.CPUs = c1.cpus
		record, _, err := c.ledger.NewTask(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range c1.runs {
			a, err := c.ledger.NewAttempt(ledger.Attempt{Task: record.ID, Project: r.Project, Name: "run: x", Worker: one.worker}, false)
			if err != nil {
				t.Fatal(err)
			}
			e := &runner.Ending{Usage: runner.Usage{Duration: one.took, Processor: one.processor}}
			if one.network {
				e.Network.Packets = 1
			}
			if _, err := c.ledger.EndAttempt(a.ID, ledger.Done, e); err != nil {
				t.Fatal(err)
			}
		}
		one := &task{c: c, record: record, request: r}
		for at, want := range map[string]time.Duration{"fast": c1.fast, "slow": c1.slow} {
			e, known, err := one.effort(c.workers[at], "run: x", c1.cpus)
			if got := e.on(c.workers[at], load.Load{}).Round(time.Millisecond); err != nil || !known || got != want {
				t.Errorf("%s: on %s it takes %v, want %v (%v, %v)", name, at, got, want, known, err)
			}
		}
		if _, known, err := one.effort(c.workers["fast"], "run: y", 0); err != nil || known {
			t.Errorf("a command that never ran is known, %v", err)
		}
		c.Close()
	}
	// Others keep processors busy that it would use. It does not get slower without end.
	e, w := effort{waits: s, work: 800, processors: 4}, newWorker(nil, fast)
	for idle, want := range map[float64]time.Duration{8: 3 * s, 4: 3 * s, 2: 5 * s, 0: 9 * s} {
		if got := e.on(w, load.Load{Processors: 8, Idle: idle}); got != want {
			t.Errorf("with %v idle processors it takes %v, want %v", idle, got, want)
		}
	}
}

// Making an environment takes minutes. Meanwhile the owner can have started something that needs
// the memory.
func TestAWorkerThatIsTakenMeanwhile(t *testing.T) {
	t.Parallel()
	h := house{}
	one := h.add(t, "one", 8, 16)
	c := h.open(t, t.TempDir())
	defer c.Close()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	r := ask("a")
	r.Environment.Install = []api.Install{{Run: "install"}}
	record, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "it installs", func() bool { return one.runs() == 1 })
	second := submit(t, c, "b", api.Settings{Memory: c.Workers(t.Context(), false)[0].Memory}) // so it has to wait for the first
	time.Sleep(lookEvery)
	one.set(func() { one.load.Available, one.load.Idle = 100<<20, 0 })
	one.end()
	eventually(t, "the first waits for memory, and the second for the first", func() bool {
		return waitsFor(c, record.ID) == "Waiting for one, which is busy with other programs." && waitsFor(c, second) == "Waiting for other steps on one."
	})
	if one.runs() != 0 {
		t.Error("a command runs all the same")
	}
	// The first one is still the first.
	one.set(func() { one.load.Available, one.load.Idle = 16<<30, 8 })
	eventually(t, "one of them runs", func() bool { return one.runs() == 1 })
	if steps := c.Workers(t.Context(), false)[0].Steps; len(steps) != 1 || steps[0].Task != record.ID {
		t.Errorf("there run %+v", steps)
	}
	for _, id := range []int64{record.ID, second} {
		eventually(t, "it runs", func() bool { return one.runs() == 1 })
		one.end()
		if end, said := outcome(t, c, id); end.State != api.Succeeded {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}
}

// Processors that are always busy make a command slower, and do not keep it from beginning, however
// long its environment took.
func TestAWorkerThatIsBusyMeanwhile(t *testing.T) {
	t.Parallel()
	h := house{}
	one := h.add(t, "one", 8, 16)
	c := h.open(t, t.TempDir())
	defer c.Close()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	r := ask("a")
	r.Environment.Install = []api.Install{{Run: "install"}}
	if _, err := c.Submit(r); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it installs", func() bool { return one.runs() == 1 })
	time.Sleep(lookEvery)
	one.set(func() { one.load.Idle = 0 })
	one.end()
	eventually(t, "it runs", func() bool { return one.runs() == 1 })
	one.end()
}

// Somebody can remove an image between the moment when tugg has fetched it and the first command
// that installs something on it. It is fetched again, and not for ever.
func TestAnImageThatDisappears(t *testing.T) {
	t.Parallel()
	for times, want := range map[int]api.State{0: api.Succeeded, 1: api.Succeeded, maxInterruptions: api.Succeeded, 1000: api.Interrupted} {
		h := house{}
		one := h.add(t, "one", 8, 16)
		one.taken = times
		c := h.open(t, t.TempDir())
		defer c.Close()
		added(t, c, api.NewWorker{Name: "one", Address: "one"})
		r := ask("a")
		r.Environment.Install = []api.Install{{Run: "install"}}
		task, err := c.Submit(r)
		if err != nil {
			t.Fatal(err)
		}
		finished := make(chan struct{})
		go func() {
			for {
				select {
				case <-finished:
					return
				case <-time.After(5 * time.Millisecond):
					one.end()
				}
			}
		}()
		end, said := outcome(t, c, task.ID)
		close(finished)
		if again := strings.Count(said, "is made again"); end.State != want || again != min(times, maxInterruptions+1) {
			t.Errorf("removed %d times, it ended as %+v after %d more tries: %s", times, end, again, said)
		}
	}
}

// A worker that reaches no registry is no reason for a task to fail, if there is another one.
func TestAWorkerWithoutTheImage(t *testing.T) {
	t.Parallel()
	h := house{}
	one, other := h.add(t, "one", 8, 16), h.add(t, "other", 2, 4)
	one.offline = true
	c := h.open(t, t.TempDir())
	c.pause = 10 * time.Millisecond
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	added(t, c, api.NewWorker{Name: "other", Address: "other"})
	for i, asked := range []int{quickTries, quickTries} { // the second time, it is known
		id := submit(t, c, fmt.Sprint(i), api.Settings{})
		eventually(t, "it runs on the other one", func() bool { return other.runs() == 1 })
		other.end()
		if end, said := outcome(t, c, id); end.State != api.Succeeded || strings.Contains(said, "one cannot run it: the registry of the image x cannot be reached from one: 403 Forbidden. The task looks for another worker.") != (i == 0) {
			t.Errorf("it ended as %+v: %s", end, said)
		}
		if one.asked != asked {
			t.Errorf("the registry was asked %d times", one.asked)
		}
	}
	other.set(func() { other.offline = true })
	r := ask("both")
	r.Environment.Image = "y"
	task, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	if end, _ := outcome(t, c, task.ID); end.State != api.Unable || !strings.Contains(end.Reason, "from one: 403") || !strings.Contains(end.Reason, "from other: 403") {
		t.Errorf("it ended as %+v", end)
	}
}

// What is known of a command holds for the environment it ran in, and so do its caches.
func TestTheSameCommandInAnotherEnvironment(t *testing.T) {
	c := house{}.open(t, t.TempDir())
	defer c.Close()
	w := newWorker(c, ledger.Worker{Name: "w", Speed: 100, UsualProcessors: 8})
	c.workers["w"] = w
	in := func(name string) *task {
		r := ask("in " + name)
		r.Environment.Name = name
		record, _, err := c.ledger.NewTask(r)
		if err != nil {
			t.Fatal(err)
		}
		return &task{c: c, record: record, request: r}
	}
	one, other := in(""), in("mac")
	if other.record.In != "mac" || one.record.In != "" {
		t.Errorf("the tasks are in %q and %q", one.record.In, other.record.In)
	}
	a, err := c.ledger.NewAttempt(ledger.Attempt{Task: one.record.ID, Project: scope(one.request), Name: "run: true", Worker: "w"}, true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.ledger.NewAttempt(ledger.Attempt{Task: other.record.ID, Project: scope(other.request), Name: "run: true", Worker: "w"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slot != 1 || b.Slot != 1 {
		t.Errorf("side by side they have the directories %d and %d", a.Slot, b.Slot)
	}
	if _, err := c.ledger.EndAttempt(a.ID, ledger.Done, &runner.Ending{Usage: runner.Usage{Duration: time.Second}}); err != nil {
		t.Fatal(err)
	}
	if _, known, err := one.effort(w, "run: true", 0); !known || err != nil {
		t.Errorf("a run in the same environment is not known, %v", err)
	}
	if _, known, err := other.effort(w, "run: true", 0); known || err != nil {
		t.Errorf("a run in another environment counts, %v", err)
	}
}
