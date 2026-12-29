package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/runner"
)

func thing(kind engine.Kind, id string, gigabytes int64) engine.Item {
	return engine.Item{Kind: kind, ID: id, Size: gigabytes * gigabyte}
}

// has puts something on a machine that was used so long ago.
func (m *machine) has(t *testing.T, c *Coordinator, worker string, item engine.Item, ago time.Duration) {
	t.Helper()
	var all []engine.Item
	m.set(func() {
		m.items = append(m.items, item)
		all = slices.Clone(m.items)
	})
	if err := c.ledger.Weighed(worker, all, nil, time.Now().Add(-ago)); err != nil {
		t.Fatal(err)
	}
}

// gone are the IDs of what was deleted, in this order, without what belonged to attempts.
func (m *machine) gone() (all []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, one := range m.removed {
		if one.Kind != engine.KindAttempt && !attemptNames.MatchString(one.ID) {
			all = append(all, one.ID)
		}
	}
	return all
}

// tidyAgain makes it due.
func (w *worker) tidyAgain() {
	w.state.Lock()
	defer w.state.Unlock()
	w.tidied = time.Time{}
}

// isTidy says that nobody is at it.
func (w *worker) isTidy() bool {
	free := w.tidying.TryLock()
	if free {
		w.tidying.Unlock()
	}
	return free
}

func (w *worker) isOver() bool {
	w.state.Lock()
	defer w.state.Unlock()
	return w.over && w.isTidy()
}

func (m *machine) timesWeighed() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.weighed
}

func TestHowMuchIsKept(t *testing.T) {
	for _, c := range []struct{ said, all, keeps, needs int64 }{ // in GB
		{0, 0, 100, 0},
		{0, 200, 40, 20},
		{0, 100, 20, 10},
		{0, 4000, 100, 20},
		{60, 4000, 60, 20},
		{300, 1000, 300, 20},
	} {
		w := alone(t, gigabyte, 1)
		give([]*worker{w}, ledger.Said{Disk: c.said * gigabyte})
		w.disk = disk{all: c.all * gigabyte}
		if keeps, needs := w.mayKeep(), w.disk.needs(); keeps != c.keeps*gigabyte || needs != c.needs*gigabyte {
			t.Errorf("of a disk with %d GB, of which its owner says %d, tugg may keep %s, and %s have to be free", c.all, c.said, megabytes(keeps), megabytes(needs))
		}
	}
}

// What was unused for longest goes first, whatever it is, and nothing that a step uses.
func TestWhatGoesFirst(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	say(t, dir, "[worker.one]\ndisk = \"10GB\"")
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	r := ask("1")
	mine := storeVolume + short(r.Project)
	one.has(t, c, "one", thing(engine.KindVolume, mine, 5), 9*time.Hour) // the step uses it now
	one.has(t, c, "one", thing(engine.KindImage, "image", 2), 8*time.Hour)
	one.has(t, c, "one", thing(engine.KindEnvironment, "environment", 3), 7*time.Hour)
	one.has(t, c, "one", thing(engine.KindVolume, "volume", 4), 6*time.Hour)
	one.has(t, c, "one", thing(engine.KindVolume, "a7", 90), 5*time.Hour) // of an attempt, and no part of this

	first := submit(t, c, "1", api.Settings{})
	eventually(t, "what is too much goes", func() bool { return len(one.gone()) >= 2 })
	host := c.worker("one")
	eventually(t, "it was weighed", func() bool { return c.Workers(t.Context(), false)[0].Kept == 9*gigabyte })
	if got := one.gone(); !slices.Equal(got, []string{"image", "environment"}) || one.runs() != 1 {
		t.Errorf("deleted are %q while %d run", got, one.runs())
	}
	if w := c.Workers(t.Context(), false)[0]; w.MayKeep != 10*gigabyte {
		t.Errorf("it may keep %s", megabytes(w.MayKeep))
	}

	// What a step uses stays, although it is too much. It goes when the step is over and nobody has used
	// anything else for longer.
	one.set(func() {
		for i := range one.items {
			if one.items[i].ID == mine {
				one.items[i].Size = 20 * gigabyte
			}
		}
	})
	host.tidyAgain()
	second := submit(t, c, "2", api.Settings{})
	eventually(t, "the rest goes", func() bool { return len(one.gone()) >= 3 && host.isOver() })
	if got := one.gone(); !slices.Equal(got[2:], []string{"volume"}) {
		t.Errorf("deleted are %q too", got[2:])
	}
	for i, id := range []int64{first, second} {
		eventually(t, "the steps run", func() bool { return one.runs() == 2-i })
		before := one.timesWeighed()
		host.tidyAgain()
		one.mu.Lock()
		close(one.ended[fmt.Sprint("a", id)])
		one.reports[fmt.Sprint("a", id)].Ending = &runner.Ending{}
		one.mu.Unlock()
		if end, said := outcome(t, c, id); end.State != api.Succeeded || strings.Contains(said, "disk") {
			t.Errorf("a step ended as %+v: %s", end, said)
		}
		eventually(t, "it is tidied after a step", func() bool { return one.timesWeighed() > before && host.isTidy() })
		if gone := slices.Contains(one.gone(), mine); gone != (i == 1) {
			t.Errorf("after %d of 2 steps with these files, it is %v that they were deleted", i+1, gone)
		}
	}
}

// What nobody has used for a month goes, even if there is room for it.
func TestWhatIsForgotten(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	one.has(t, c, "one", thing(engine.KindEnvironment, "old", 1), 31*24*time.Hour)
	one.has(t, c, "one", thing(engine.KindEnvironment, "recent", 1), 29*24*time.Hour)
	if err := c.tidy(t.Context(), c.worker("one")); err != nil {
		t.Error(err)
	}
	if got := one.gone(); !slices.Equal(got, []string{"old"}) {
		t.Errorf("deleted are %q", got)
	}
	if known, err := c.ledger.HasEnvironment("one", "old"); known || err != nil {
		t.Errorf("what was deleted is known: %v, %v", known, err)
	}
	// Something that cannot be deleted does not keep the rest from that, and somebody can have deleted
	// something without tugg.
	one.has(t, c, "one", thing(engine.KindEnvironment, "older", 1), 40*24*time.Hour)
	one.set(func() {
		one.items = slices.DeleteFunc(one.items, func(i engine.Item) bool { return i.ID == "recent" })
		one.away = errors.New("asleep")
	})
	if err := c.tidy(t.Context(), c.worker("one")); err == nil {
		t.Error("a machine that does not answer was tidied")
	}
	one.set(func() { one.away = nil })
	if err := c.tidy(t.Context(), c.worker("one")); err != nil {
		t.Error(err)
	}
	if known, _ := c.ledger.Kept("one"); len(known) != 0 || !slices.Equal(one.gone(), []string{"old", "older"}) {
		t.Errorf("it has %+v, and deleted are %q", known, one.gone())
	}
}

// On a disk that is nearly full, tugg gives up what it has, and a step waits for that. What Time Machine still
// has of it is not deleted a second time.
func TestADiskThatIsNearlyFull(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	one.load.Disk, one.load.Free, one.load.Snapshots = 100*gigabyte, 5*gigabyte, true
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	for i, id := range []string{"first", "second", "third", "fourth"} {
		one.has(t, c, "one", thing(engine.KindVolume, id, 3), time.Duration(9-i)*time.Hour)
	}
	host := c.worker("one")
	eventually(t, "somebody has looked", func() bool { host.look(); return c.lacks(host) == 5*gigabyte })
	id := submit(t, c, "1", api.Settings{})
	eventually(t, "it runs", func() bool { return one.runs() == 1 })
	if got := one.gone(); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("before the step, %q were deleted", got)
	}
	one.end()
	if _, said := outcome(t, c, id); !strings.Contains(said, "The disk of one is nearly full.") {
		t.Errorf("it says %q", said)
	}
	if lacks := c.lacks(host); lacks > 0 {
		t.Errorf("although 6 GB were deleted, %s more have to go", megabytes(lacks))
	}
	host.tidyAgain()
	if err := c.tidy(t.Context(), host); err != nil || len(one.gone()) != 2 {
		t.Errorf("the next time, %q were deleted, %v", one.gone(), err)
	}
	// Without snapshots, what is said to be free is.
	one.set(func() { one.load.Snapshots = false })
	eventually(t, "that is known", func() bool { host.look(); return c.lacks(host) == 5*gigabyte })
	if err := c.tidy(t.Context(), host); err != nil || len(one.gone()) != 4 {
		t.Errorf("in the end, %q were deleted, %v", one.gone(), err)
	}
}

// A virtual machine that does not run is deleted as a whole, and in one that runs, what no step uses.
// A step does not wait for long until a disk is tidied that is slow because it is full.
func TestADiskThatIsSlow(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	one.load.Disk, one.load.Free = 100*gigabyte, 5*gigabyte
	c := h.open(t, dir)
	defer c.Close()
	c.hurry = 10 * time.Millisecond
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	one.has(t, c, "one", thing(engine.KindVolume, "first", 6), time.Hour)
	one.set(func() { one.hangs = true })
	id := submit(t, c, "1", api.Settings{})
	eventually(t, "it runs", func() bool { return one.runs() == 1 })
	eventually(t, "the disk is being tidied beside it", func() bool { return !c.worker("one").isTidy() })
	if got := one.gone(); len(got) > 0 {
		t.Errorf("%q were deleted without being weighed", got)
	}
	one.end()
	if end, _ := outcome(t, c, id); end.State != api.Succeeded {
		t.Errorf("it ended as %+v", end)
	}
}

func TestTheDisksOfVirtualMachines(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	host, mac := h.addMac(t, "mac", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	say(t, dir, "[worker.mac]\ndisk = \"10GB\"")
	added(t, c, api.NewWorker{Name: "mac", Address: "mac"})
	mac.set(func() { mac.disks = map[int]int64{1: 6 * gigabyte, 2: 3 * gigabyte, 3: 4 * gigabyte} })
	at := func(number int) engine.Item {
		return engine.Item{Kind: kindDisk, ID: fmt.Sprint(number)}
	}
	if err := c.ledger.Weighed("mac", []engine.Item{at(1), at(2), at(3)}, nil, time.Now().Add(-8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	inside := mac.at(1)
	inside.has(t, c, machineName("mac", 1), thing(engine.KindEnvironment, "inside", 1), 9*time.Hour)
	mac.at(2).has(t, c, machineName("mac", 2), thing(engine.KindEnvironment, "gone", 1), 9*time.Hour)
	host.has(t, c, "mac", thing(engine.KindEnvironment, "beside", 1), 9*time.Hour)
	if err := c.ledger.Use("mac", []engine.Item{at(3)}); err != nil {
		t.Fatal(err)
	}

	id := submitWith(t, c, "1", api.Settings{})
	eventually(t, "it is tidied", func() bool { return c.Workers(t.Context(), false)[0].Kept == 10*gigabyte })
	eventually(t, "the step runs", func() bool { return slices.Equal(mac.steps(), []int{1}) })
	disks, _ := hosted{mac}.Sizes(t.Context())
	if len(disks) != 2 || disks[2] != 0 || !slices.Equal(inside.gone(), []string{"inside"}) || !slices.Equal(host.gone(), []string{"beside"}) {
		t.Errorf("there are the disks %v; deleted are %q in the machine that runs and %q beside it", disks, inside.gone(), host.gone())
	}
	if known, err := c.ledger.HasEnvironment(machineName("mac", 2), "gone"); known || err != nil {
		t.Errorf("what was on a disk that is gone is known: %v, %v", known, err)
	}
	kept, err := c.ledger.Kept(machineName("mac", 1))
	if err != nil || slices.ContainsFunc(kept, func(k ledger.Kept) bool { return k.Kind == kindDisk }) {
		t.Errorf("a virtual machine has disks of its own: %+v, %v", kept, err)
	}
	inside.end()
	if end, said := outcome(t, c, id); end.State != api.Succeeded {
		t.Errorf("it ended as %+v: %s", end, said)
	}
}

// What a step has said it needs stays known while it is still being made, whenever somebody looks at the machine. So
// it cannot stay there without anybody who would delete it.
func TestWhatIsBeingMadeStaysKnown(t *testing.T) {
	t.Parallel()
	h := house{}
	one := h.add(t, "one", 8, 16)
	c := h.open(t, t.TempDir())
	defer c.Close()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	r := ask("1")
	r.Environment.Install = []api.Install{{Run: "make a tool"}}
	id, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the environment is being made", func() bool { return one.runs() == 1 })
	host := c.worker("one")
	eventually(t, "what the step itself has begun is over", host.isTidy)
	time.Sleep(1100 * time.Millisecond) // it was noted long before
	if err := c.tidy(t.Context(), host); err != nil {
		t.Fatal(err)
	}
	kept, err := c.ledger.Kept("one")
	if err != nil || !slices.ContainsFunc(kept, func(k ledger.Kept) bool { return k.Kind == engine.KindEnvironment }) {
		t.Errorf("known are %+v, %v", kept, err)
	}
	one.end()
	eventually(t, "the command runs", func() bool { return one.runs() == 1 })
	one.end()
	if end, said := outcome(t, c, id.ID); end.State != api.Succeeded {
		t.Errorf("it ended as %+v: %s", end, said)
	}
}

// After a restart, nothing is deleted from under a step that goes on, although its task has not said yet what it
// uses.
func TestNothingGoesBeforeAStepIsKnown(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	submit(t, c, "1", api.Settings{})
	eventually(t, "it runs", func() bool { return one.runs() == 1 })
	host, volume := c.worker("one"), engine.Item{Kind: engine.KindVolume, ID: "x"}
	if used, err := host.isUsed(volume); used || err != nil {
		t.Errorf("something that no step uses is used: %v, %v", used, err)
	}
	if used, err := host.isUsed(engine.Item{Kind: engine.KindVolume, ID: storeVolume + short("/p")}); !used || err != nil {
		t.Errorf("the files of the step are not used: %v, %v", used, err)
	}
	c.mu.Lock()
	for _, task := range c.tasks {
		task.mu.Lock()
		task.uses = nil
		task.mu.Unlock()
	}
	c.mu.Unlock()
	if used, err := host.isUsed(volume); !used || err != nil {
		t.Errorf("with a step that has not said what it uses, %v, %v", used, err)
	}
	one.end()
}

// The coordinator's computer has a limit too. What ended or was used first goes first, and nothing of a task that
// goes on.
func TestWhatTheCoordinatorKeeps(t *testing.T) {
	t.Parallel()
	c := away(t, withWorker(t)) // where tasks wait
	defer func() { c.Close() }()
	c.giving.Lock() // the limits are the test's, not the owner's
	defer c.giving.Unlock()
	c.own.mu.Lock()
	c.own.last = time.Now() // nor does it matter how full this computer's disk is
	c.own.mu.Unlock()
	const mb = 1 << 20
	file := func(name string, ago time.Duration) string {
		t.Helper()
		content := strings.Repeat(name, 4*mb/len(name))
		hash := sha256.Sum256([]byte(content))
		sum, at := hex.EncodeToString(hash[:]), time.Now().Add(-ago)
		if err := errors.Join(c.store.Put(sum, strings.NewReader(content)), os.Chtimes(c.Dir+"/files/"+sum[:2]+"/"+sum, at, at)); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	needed, old, newer, last := file("needed", 90*time.Hour), file("old", 80*time.Hour), file("new", 60*time.Hour), file("last", time.Minute)
	r := ask("open")
	r.Environment.Install = []api.Install{{Run: "x", Files: []runner.File{{Path: "f", Sum: needed, Size: 1}}}}
	open, _, err := c.ledger.NewTask(r)
	if err != nil {
		t.Fatal(err)
	}
	ended := func(key string, ago time.Duration) int64 {
		t.Helper()
		task, _, err := c.ledger.NewTask(ask(key))
		task.State, task.Ended = api.Succeeded, time.Now().Add(-ago).UTC()
		_, err2 := c.ledger.EndTask(task)
		if err := errors.Join(err, err2, os.WriteFile(c.journalPath(task.ID), make([]byte, 4*mb), 0o600)); err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	early, late := ended("early", 70*time.Hour), ended("late", 50*time.Hour)
	there := func() (all []string) {
		for name, sum := range map[string]string{"needed": needed, "old": old, "new": newer, "last": last} {
			if f, err := c.store.Open(sum); err == nil {
				f.Close()
				all = append(all, name)
			}
		}
		for name, id := range map[string]int64{"open": open.ID, "early": early, "late": late} {
			if _, err := c.ledger.Task(id); err == nil {
				all = append(all, name)
			} else if !errors.Is(err, ledger.ErrDeleted) {
				t.Error(err)
			}
		}
		slices.Sort(all)
		return all
	}
	limited := func(megabytes int64, on disk, want ...string) {
		t.Helper()
		c.own.state.Lock()
		c.own.limit = megabytes * mb
		c.own.state.Unlock()
		c.own.mu.Lock()
		err := c.trimOn(on)
		c.own.mu.Unlock()
		if slices.Sort(want); err != nil || !slices.Equal(there(), want) {
			t.Errorf("with %d MB, there are %q, want %q; %v", megabytes, there(), want, err)
		}
	}
	limited(100, disk{}, "needed", "old", "new", "last", "open", "early", "late")
	if kept, may := c.ownDisk(); kept < 24*mb || kept > 26*mb || may != 100*mb {
		t.Errorf("it keeps %s of %s", megabytes(kept), megabytes(may))
	}
	limited(100, disk{free: 7 * mb, all: 100 * mb}, "needed", "new", "last", "open", "early", "late") // it lacks 3
	limited(100, disk{free: 7 * mb, all: 100 * mb, holds: true}, "needed", "new", "last", "open", "early", "late")
	limited(18, disk{}, "needed", "new", "last", "open", "late")
	if _, err := os.Stat(c.journalPath(early)); err == nil {
		t.Error("the log of a task that was deleted is there")
	}
	limited(1, disk{}, "needed", "last", "open") // which was used just now
	if err := c.Events(t.Context(), late, func(api.Event) error { return nil }); !errors.Is(err, ledger.ErrDeleted) {
		t.Errorf("the log of a task that was deleted: %v", err)
	}
}
