package coordinator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/config"
	"github.com/gotry-io/tugg/internal/ledger"
)

// What the owner writes holds from the next command on, and for what waits or runs. A step that runs keeps
// what it needs.
func TestTheOwnerSaysSomethingElse(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	limit := func(attempt int) (limit int64) {
		one.set(func() { limit = one.limits[fmt.Sprint("a", attempt)].Limit })
		return limit
	}
	is := func(processors int, memory int64, labels ...string) {
		t.Helper()
		if w := c.Workers(t.Context(), false)[0]; w.Processors != processors || w.Memory != memory || !slices.Equal(w.Labels, labels) {
			t.Errorf("it is %+v", w)
		}
	}

	first := submit(t, c, "1", api.Settings{})
	eventually(t, "the first has everything", func() bool { return limit(1) == 12*gb })
	one.set(func() { one.uses["a1"] = 5 * gb })

	// More reaches one that is alone, too. With less than it uses, what it was lent beyond that goes back.
	say(t, dir, "[worker.one]\nmemory = \"14GB\"")
	eventually(t, "the first has more", func() bool { return limit(1) == 14*gb })
	say(t, dir, "[worker.one]\nmemory = \"4GB\"")
	eventually(t, "the first has what it uses", func() bool { return limit(1) == 5*gb+moreMemory })
	say(t, dir, "[worker.one]\nmemory = \"14GB\"")
	eventually(t, "the first has more again", func() bool { return limit(1) == 14*gb })

	// With less again, the next one waits.
	say(t, dir, "[worker.one]\nmemory = \"4GB\"\ncpus = 2\nlabels = [\"home\"]")
	second := submit(t, c, "2", api.Settings{On: []string{"home"}, Memory: 2 * gb})
	is(2, 4*gb, "home")
	eventually(t, "the first has what it uses again", func() bool { return limit(1) == 5*gb+moreMemory })
	eventually(t, "the second waits", func() bool { return waitsFor(c, second) == "Waiting for other steps on one." })

	// More, without a further command.
	say(t, dir, "[worker.one]\nmemory = \"8GB\"\ncpus = 2\nlabels = [\"home\"]")
	eventually(t, "the second runs beside it", func() bool { return one.runs() == 2 })
	is(2, 8*gb, "home")

	// What a step has declared stays with it.
	say(t, dir, "[worker.one]\nmemory = \"1GB\"")
	eventually(t, "it holds", func() bool { return c.worker("one").memory() == gb })
	third := submit(t, c, "3", api.Settings{})
	time.Sleep(divideEvery + time.Second/2)
	if got := limit(2); got != 2*gb || one.runs() != 2 {
		t.Errorf("the second one has %s of the 2 GB that it has declared, and %d run", megabytes(got), one.runs())
	}

	// One that is wrong is refused, and what was said last holds, also for the next coordinator.
	for _, wrong := range []string{
		"[worker.one]\nmemory = \"17GB\"", "[worker.one]\ncpus = 9", "[worker.one]\nmemory = \"100MB\"", "[worker.one]\nlabels = [\"a b\"]", "[worker.one]\nmemory = \"1",
	} {
		say(t, dir, wrong)
		if _, err := c.Submit(ask("4")); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, config.FileName)) {
			t.Errorf("with %q, a command was taken: %v", wrong, err)
		}
		if problem := c.configProblem(); !strings.Contains(problem, "Commands are refused until that is right.") {
			t.Errorf("with %q, the problem is %q", wrong, problem)
		}
	}
	is(7, gb)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.open(t, dir)
	is(7, gb)

	// Without a word, it is the usual part again.
	if err := os.Remove(filepath.Join(dir, config.FileName)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it holds", func() bool { return c.worker("one").memory() == 12*gb })
	is(7, 12*gb)
	eventually(t, "all run", func() bool { return one.runs() == 3 })
	one.end()
	for _, id := range []int64{first, second, third} {
		if end, said := outcome(t, c, id); end.State != api.Succeeded {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}
	say(t, dir, "[worker.one]\n[worker.nobody]\ncpus = 1")
	if problem := c.configProblem(); !strings.HasSuffix(problem, config.FileName+" names nobody, which is not a worker.") {
		t.Errorf("the problem is %q", problem)
	}
}

// A step that has declared its memory never begins with less. If its worker gives less by the time its
// environment is made, it looks for another one.
func TestLessThanAStepHasDeclared(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	one := h.add(t, "one", 8, 16)
	c := h.open(t, dir)
	defer c.Close()
	added(t, c, api.NewWorker{Name: "one", Address: "one"})
	r := ask("1")
	r.Environment.Install, r.Settings.Memory = []api.Install{{Run: "install"}}, 6<<30
	task, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the environment is made", func() bool { return one.runs() == 1 })
	say(t, dir, "[worker.one]\nmemory = \"4GB\"")
	eventually(t, "it holds", func() bool { return c.worker("one").memory() == 4<<30 })
	one.end()
	if end, said := outcome(t, c, task.ID); end.State != api.Unable || !strings.Contains(end.Reason, "it needs 6 GB of memory, and one can give it 4 GB") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
}

func TestARoomThatGetsSmaller(t *testing.T) {
	const gb = 1 << 30
	w := alone(t, 8*gb, 4)
	claim := func(n need) (*claim, error) {
		c := &claim{wants: w}
		return c, w.room.claim(t.Context(), c, n, time.Minute, func() {})
	}
	first, err := claim(need{memory: 4 * gb, declared: true, processors: 3})
	if err != nil {
		t.Fatal(err)
	}
	// One that waits when it happens is refused, if that is less than it has declared.
	refused := make(chan error)
	go func() {
		_, err := claim(need{memory: 6 * gb, declared: true, processors: 1})
		refused <- err
	}()
	eventually(t, "it waits", func() bool { w.room.mu.Lock(); defer w.room.mu.Unlock(); return len(w.room.queue) == 1 })
	give([]*worker{w}, ledger.Said{Memory: 5 * gb, Processors: 2})
	if err := <-refused; !errors.Is(err, errLess) {
		t.Errorf("it got %v", err)
	}
	// The first has three processors, and two are for all.
	if free := w.room.free(); free != -1 || w.room.when(w, need{memory: gb, processors: 1}, nil) == 0 {
		t.Errorf("%d processors are free", free)
	}
	w.room.release(first)
	second, err := claim(need{memory: 5 * gb, declared: true, processors: 0})
	if err != nil || !slices.Equal(second.share.processors, []int{0, 1}) {
		t.Errorf("the next one has %+v, %v", second.share, err)
	}
	give([]*worker{w}, ledger.Said{})
	if free := w.room.free(); free != 2 {
		t.Errorf("%d processors are free after that", free)
	}
	third, err := claim(need{memory: gb, declared: true, processors: 1})
	if err != nil || !slices.Equal(third.share.processors, []int{2}) {
		t.Errorf("the third has %+v, %v", third.share, err)
	}
}
