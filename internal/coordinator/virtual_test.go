package coordinator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/virtual"
)

// A mac starts virtual machines, whose steps run for as long as a test wants.
type mac struct {
	t      *testing.T
	memory int64

	mu      sync.Mutex
	lacks   []string
	got     string // as the disk
	inside  map[int]*machine
	running map[int]string // and whose turn it is
	sizes   map[int]int64
	used    map[int]int64
	disks   map[int]int64
	starts  int
	fails   error // instead of starting one
	cleared bool
}

func (h house) addMac(t *testing.T, name string, processors int, gigabytes int64) (*machine, *mac) {
	m := h.add(t, name, processors, gigabytes/2) // for containers
	m.mac = &mac{t: t, memory: gigabytes << 30, inside: map[int]*machine{}, running: map[int]string{}, sizes: map[int]int64{}, used: map[int]int64{}}
	return m, m.mac
}

func (m *mac) set(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

// at is the machine with this number, with what its disk keeps from one start to the next.
func (m *mac) at(number int) *machine {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inside[number] == nil {
		m.inside[number] = house{}.add(m.t, fmt.Sprintf("virtual %d", number), 8, 16)
	}
	return m.inside[number]
}

// on lists those that run.
func (m *mac) on() (all []int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.running))
}

// steps lists the machines in which a step runs.
func (m *mac) steps() (all []int) {
	for _, number := range m.on() {
		if m.at(number).runs() > 0 {
			all = append(all, number)
		}
	}
	return all
}

type hosted struct{ *mac }

func (m hosted) Close() error { return nil }

func (m hosted) Memory(context.Context) (int64, error) {
	if m.mac == nil {
		return 0, nil
	}
	return m.memory, nil
}

func (m hosted) Missing(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.lacks), nil
}

func (m hosted) Put(_ context.Context, disk io.Reader) error {
	b, err := io.ReadAll(disk)
	m.set(func() {
		m.got, m.lacks = string(b), slices.DeleteFunc(m.lacks, func(one string) bool { return one == virtual.MissingDisk })
	})
	return err
}

func (m hosted) Fetch(context.Context) error {
	m.set(func() {
		m.lacks = slices.DeleteFunc(m.lacks, func(one string) bool { return one == virtual.MissingProgram })
	})
	return nil
}

func (m hosted) Start(_ context.Context, number int, turn string, _ int, memory int64) (Machine, error) {
	inside := m.at(number)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails != nil {
		return nil, m.fails
	}
	if len(m.lacks) > 0 {
		return nil, virtual.ErrLacking
	}
	if m.running[number] == "" {
		m.starts++
	}
	m.running[number], m.sizes[number] = turn, memory
	inside.set(func() { inside.away = nil })
	return inside, nil
}

func (m hosted) Use(_ context.Context, number int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.used[number], nil
}

func (m hosted) End(_ context.Context, number int, turn string) error {
	inside, other := m.at(number), false
	m.set(func() {
		if other = m.running[number] != turn; !other {
			delete(m.running, number)
			m.used[number] = 0
		}
	})
	if other {
		return nil
	}
	inside.set(func() { inside.away = errors.New("the machine does not run") })
	return nil
}

func (m hosted) Running(context.Context) (map[int]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.running), nil
}

func (m hosted) Sizes(context.Context) (map[int]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.disks), nil
}

func (m hosted) Delete(_ context.Context, number int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running[number] != "" {
		return errors.New("it runs")
	}
	delete(m.disks, number)
	delete(m.inside, number)
	return nil
}

func (m hosted) Remove(context.Context) error {
	m.set(func() { m.running, m.inside, m.cleared = map[int]string{}, map[int]*machine{}, true })
	return nil
}

// submitWith submits a command that starts containers.
func submitWith(t *testing.T, c *Coordinator, key string, s api.Settings) int64 {
	t.Helper()
	r := ask(key)
	r.Settings, r.Step.Containers = s, true
	task, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// Each step that starts containers gets a virtual machine, which runs as long as the step.
func TestStepsThatStartContainers(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	host, mac := h.addMac(t, "mac", 8, 16)
	mac.lacks, host.brings = []string{virtual.MissingDisk, virtual.MissingProgram}, []byte("a disk")
	c := h.open(t, dir)
	defer func() { c.Close() }()
	if w := added(t, c, api.NewWorker{Name: "mac", Address: "mac"}); !w.Virtual || w.Memory != 12<<30 {
		t.Errorf("it was added as %+v", w)
	}

	one := submitWith(t, c, "1", api.Settings{})
	eventually(t, "the disk is made in a container on the machine", func() bool { return host.runs() == 1 })
	if len(mac.on()) > 0 || len(host.allowed) > 0 {
		t.Errorf("before that, %v run, and %v have all rights", mac.on(), host.allowed)
	}
	host.end()
	eventually(t, "the step runs", func() bool { return slices.Equal(mac.steps(), []int{1}) })
	if mac.got != "a disk" || len(mac.lacks) > 0 || len(mac.at(1).allowed) != 1 {
		t.Errorf("it got %q as its disk and lacks %v; %v have all rights", mac.got, mac.lacks, mac.at(1).allowed)
	}
	if mac.sizes[1] != 12<<30+spareMemory {
		t.Errorf("the machine can take %s", megabytes(mac.sizes[1]))
	}
	two := submitWith(t, c, "2", api.Settings{})
	eventually(t, "another one has a machine of its own", func() bool { return slices.Equal(mac.steps(), []int{1, 2}) })
	if w := c.Workers(t.Context(), true); len(w) != 1 || len(w[0].Steps) != 2 || w[0].Steps[0].Memory != usualMemory+ownMemory || w[0].Steps[0].Now == nil {
		t.Errorf("the workers are described as %+v", w)
	}

	// The next coordinator finds the machines and what runs in them.
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.open(t, dir)
	eventually(t, "the steps are known again", func() bool { return len(c.Workers(t.Context(), false)[0].Steps) == 2 })
	mac.at(1).end()
	eventually(t, "a machine ends with its step", func() bool { return slices.Equal(mac.on(), []int{2}) })
	mac.at(2).end()
	for _, id := range []int64{one, two} {
		if end, said := outcome(t, c, id); end.State != api.Succeeded || end.Worker != "mac" {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}
	if mac.starts != 2 || len(mac.on()) > 0 {
		t.Errorf("machines were started %d times, and %v still run", mac.starts, mac.on())
	}

	// What a step without containers does has nothing to do with them.
	host.brings = nil
	three := submit(t, c, "3", api.Settings{})
	eventually(t, "it runs in a container on the machine", func() bool { return host.runs() == 1 })
	host.end()
	if end, _ := outcome(t, c, three); end.State != api.Succeeded || len(host.allowed) > 0 {
		t.Errorf("it ended as %+v, and %v had all rights", end, host.allowed)
	}

	if err := c.RemoveWorker(t.Context(), "mac", false); err != nil || !mac.cleared || len(c.list()) > 0 {
		t.Errorf("removing it: %v; its machines are gone: %t; the workers are %d", err, mac.cleared, len(c.list()))
	}
}

// A machine that nobody needs is ended, also if it was started by a coordinator that was killed.
func TestAMachineThatWasLeft(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	_, mac := h.addMac(t, "mac", 8, 16)
	c := h.open(t, dir)
	added(t, c, api.NewWorker{Name: "mac", Address: "mac"})
	going := submitWith(t, c, "1", api.Settings{})
	eventually(t, "it runs", func() bool { return slices.Equal(mac.steps(), []int{1}) })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	var before string
	turn := func() (now string) { mac.set(func() { now = mac.running[1] }); return now }
	mac.set(func() { before, mac.running[7] = mac.running[1], "somebody's" })
	c = h.open(t, dir)
	defer c.Close()
	c.Workers(t.Context(), true)
	eventually(t, "the one that nobody needs has ended", func() bool { return slices.Equal(mac.on(), []int{1}) })
	eventually(t, "the other one belongs to the new coordinator", func() bool { return turn() != before })
	// What the killed one has asked for can arrive as late as this.
	if err := (hosted{mac}).End(t.Context(), 1, before); err != nil {
		t.Error(err)
	}
	mac.at(1).end()
	if end, said := outcome(t, c, going); end.State != api.Succeeded || strings.Contains(said, "interrupted") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
}

// Containers and machines share what the owner gives. Machines take memory for themselves, too, and what they
// have taken for files they keep.
func TestMemoryOfVirtualMachines(t *testing.T) {
	t.Parallel()
	h := house{}
	host, mac := h.addMac(t, "mac", 8, 16)
	dir := t.TempDir()
	c := h.open(t, dir)
	defer c.Close()
	say(t, dir, "[worker.mac]\nmemory = \"17GB\"")
	if _, err := c.AddWorker(t.Context(), api.NewWorker{Name: "mac", Address: "mac"}); err == nil || !strings.Contains(err.Error(), "16 GB") {
		t.Errorf("it was given more than it has: %v", err)
	}
	say(t, dir, "[worker.mac]\nmemory = \"6GB\"")
	if w := added(t, c, api.NewWorker{Name: "mac", Address: "mac"}); w.Memory != 6<<30 {
		t.Errorf("it was added with %+v", w)
	}
	limit := func(m *machine) (limit int64) {
		m.set(func() {
			for _, one := range m.limits {
				limit = one.Limit
			}
		})
		return limit
	}
	one := submitWith(t, c, "1", api.Settings{})
	eventually(t, "it runs", func() bool { return len(mac.steps()) == 1 })
	if got := limit(mac.at(1)); got != usualMemory+lentMemory {
		t.Errorf("alone, it can use %s", megabytes(got))
	}
	// It gets more when it uses more, up to what there is.
	uses := func(memory int64) {
		mac.at(1).set(func() {
			for id := range mac.at(1).ended {
				mac.at(1).uses[id] = memory
			}
		})
	}
	uses(5 << 29)
	eventually(t, "it can use more", func() bool { return limit(mac.at(1)) == 5<<29+moreMemory+lentMemory })
	uses(5 << 30)
	eventually(t, "it can use all but what its machine takes", func() bool { return limit(mac.at(1)) == 6<<30-ownMemory })
	// What it does not use any more can still be with its machine.
	uses(1 << 29)
	mac.set(func() { mac.used[1] = 5<<30 + ownMemory })
	two := submit(t, c, "2", api.Settings{})
	eventually(t, "a container has to wait", func() bool { return waitsFor(c, two) == "Waiting for other steps on mac." })
	time.Sleep(2 * divideEvery)
	if host.runs() > 0 {
		t.Error("a container got memory that a machine has")
	}
	mac.set(func() { mac.used[1] = 2<<30 + ownMemory })
	eventually(t, "the container runs", func() bool { return host.runs() == 1 })
	mac.at(1).end()
	host.end()
	for _, id := range []int64{one, two} {
		if end, said := outcome(t, c, id); end.State != api.Succeeded {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}
	three := submitWith(t, c, "3", api.Settings{Memory: 6 << 30})
	if end, _ := outcome(t, c, three); end.State != api.Unable || !strings.Contains(end.Reason, "mac can give it 5.5 GB") {
		t.Errorf("one that needs too much ended as %+v", end)
	}
}

// A worker that cannot start any, or does not get one to run, says nothing about others.
func TestWhereNoMachineStarts(t *testing.T) {
	t.Parallel()
	h := house{}
	linux := h.add(t, "linux", 8, 16)
	c := h.open(t, t.TempDir())
	defer c.Close()
	added(t, c, api.NewWorker{Name: "linux", Address: "linux"})
	if end, _ := outcome(t, c, submitWith(t, c, "1", api.Settings{})); end.State != api.Unable || !strings.Contains(end.Reason, "no worker offers that (linux). It takes a Mac") {
		t.Errorf("without a Mac, it ended as %+v", end)
	}
	host, broken := h.addMac(t, "broken", 16, 32)
	_, whole := h.addMac(t, "whole", 4, 8)
	broken.fails = fmt.Errorf("%w: the framework says no", virtual.ErrFailed)
	added(t, c, api.NewWorker{Name: "broken", Address: "broken"})
	added(t, c, api.NewWorker{Name: "whole", Address: "whole"})
	two := submitWith(t, c, "2", api.Settings{})
	eventually(t, "it runs on the other one", func() bool { return len(whole.steps()) == 1 })
	whole.at(1).end()
	if end, said := outcome(t, c, two); end.State != api.Succeeded || !strings.Contains(said, "broken cannot run it: no virtual machine starts on broken: ") || !strings.Contains(said, "the framework says no") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	three := submit(t, c, "3", api.Settings{})
	eventually(t, "an ordinary step still runs on the strongest", func() bool { return host.runs() == 1 })
	host.end()
	if end, _ := outcome(t, c, three); end.State != api.Succeeded || linux.runs() > 0 {
		t.Errorf("it ended as %+v", end)
	}
	r := ask("4")
	r.Step.Containers, r.Environment.System = true, engine.MacOS
	if _, err := c.Submit(r); err == nil {
		t.Error("a command on macOS can start containers")
	}
}

// The Mac was restarted, and a new version of tugg needs another disk. What the step had in its machine is
// free then, because making the disk can need it.
func TestAMachineThatNeedsANewDisk(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	host, mac := h.addMac(t, "mac", 8, 16)
	host.brings, host.load.Available = []byte("a disk"), 16<<30
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "mac", Address: "mac"})
	id := submitWith(t, c, "1", api.Settings{Memory: 11 << 30})
	eventually(t, "it runs", func() bool { return slices.Equal(mac.steps(), []int{1}) })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	mac.at(1).set(func() { clear(mac.inside[1].ended) })
	mac.set(func() { clear(mac.running); mac.lacks = []string{virtual.MissingDisk} })
	c = h.open(t, dir)
	eventually(t, "the disk is made", func() bool { return host.runs() == 1 })
	host.end()
	eventually(t, "it runs again", func() bool { return slices.Equal(mac.steps(), []int{1}) })
	mac.at(1).end()
	if end, said := outcome(t, c, id); end.State != api.Succeeded || !strings.Contains(said, "It was interrupted and runs again.") || strings.Contains(said, "It runs on") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
}

// After an upgrade, a machine is asked whether it can start virtual ones, which get no more than tugg had there.
func TestMachinesAfterAnUpgrade(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	_, mac := h.addMac(t, "mac", 8, 16)
	h["mac"].mac = nil // which an older version does not see
	c := h.open(t, dir)
	if w := added(t, c, api.NewWorker{Name: "mac", Address: "mac"}); w.Virtual {
		t.Errorf("it was added as %+v", w)
	}
	record := c.worker("mac").Worker
	record.UsualMemory = 5 << 30 // which its owner had said to that version
	if err := errors.Join(c.ledger.SetWorker(record), c.Close()); err != nil {
		t.Fatal(err)
	}
	h["mac"].mac = mac
	c = h.openWith(t, dir, "a newer program")
	defer func() { c.Close() }()
	id := submitWith(t, c, "1", api.Settings{}) // at once, before anybody has looked at the machine
	eventually(t, "it runs", func() bool { return len(mac.steps()) == 1 })
	mac.at(1).end()
	if end, said := outcome(t, c, id); end.State != api.Succeeded {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	if w := c.Workers(t.Context(), false); !w[0].Virtual || w[0].Memory != 5<<30 {
		t.Errorf("it is described as %+v", w)
	}
	if all, err := c.ledger.Workers(); err != nil || len(all) != 1 || all[0].Virtual != 5<<30 {
		t.Errorf("the ledger has %+v, %v", all, err)
	}
}
