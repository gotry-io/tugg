package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/runner"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecordsOutliveTheProgram(t *testing.T) {
	path := filepath.Join(t.TempDir(), "with space?and#signs.db")
	l, err := Open(path)
	must(t, err)
	must(t, l.SetWorker(Worker{Name: "a.example.com", UsualMemory: 5, UsualProcessors: 2}))
	must(t, l.SetWorker(Worker{Name: "a.example.com", UsualMemory: 6, UsualProcessors: 2}))
	must(t, l.SetImage("x:1", "arm64", Image{"x@1", "app"}))
	request := api.Request{Key: "one", Command: "make check", Name: "project"}
	task, first, err := l.NewTask(request)
	must(t, err)
	if again, second, err := l.NewTask(request); err != nil || !first || second || again.ID != task.ID || again.Command != "make check" {
		t.Errorf("a request that came twice: %v, %v, %+v, %v", first, second, again, err)
	}
	must(t, l.Close())

	l, err = Open(path)
	must(t, err)
	defer l.Close()
	if w, err := l.Workers(); err != nil || len(w) != 1 || w[0].Name != "a.example.com" || w[0].UsualMemory != 6 {
		t.Errorf("workers: %+v, %v", w, err)
	}
	if i, err := l.Image("x:1", "arm64"); err != nil || i.User != "app" {
		t.Errorf("image: %+v, %v", i, err)
	}
	if _, err := l.Image("x:1", "amd64"); !errors.Is(err, ErrUnknown) {
		t.Errorf("an image for another architecture: %v", err)
	}
	open, err := l.Open()
	if err != nil || len(open) != 1 || open[0].ID != task.ID || open[0].Command != "make check" {
		t.Fatalf("open tasks: %+v, %v", open, err)
	}
	if r, err := l.Request(task.ID); err != nil || r.Command != "make check" {
		t.Errorf("request: %+v, %v", r, err)
	}
	task.State = api.Succeeded
	_, err = l.EndTask(task)
	must(t, err)
	task.State = api.Running
	must(t, l.SetTask(task))
	task.State = api.Failed
	_, err = l.EndTask(task)
	must(t, err)
	if got, err := l.Task(task.ID); err != nil || got.State != api.Succeeded {
		t.Errorf("a task that had ended is now %+v, %v", got, err)
	}
	if open, err := l.Open(); err != nil || len(open) != 0 {
		t.Errorf("open tasks: %+v, %v", open, err)
	}
	if _, err := l.Task(99); !errors.Is(err, ErrUnknown) {
		t.Errorf("a task that does not exist: %v", err)
	}
	if err := l.CancelTask(99); !errors.Is(err, ErrUnknown) {
		t.Errorf("canceling a task that does not exist: %v", err)
	}
}

func TestAnAttemptHasOneResult(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	task, _, err := l.NewTask(api.Request{})
	must(t, err)
	next := func() Attempt {
		a, err := l.NewAttempt(Attempt{Task: task.ID, Project: "p", Name: "n", Step: "s", Worker: "w", Memory: 7}, false)
		must(t, err)
		return a
	}
	a, b := next(), next()
	must(t, l.LimitAttempt(b.ID, 9)) // it has not begun, so this has no effect
	must(t, l.BeginAttempt(a.ID, 8))
	must(t, l.LimitAttempt(a.ID, 9))
	if active, err := l.Active("w"); err != nil || len(active) != 2 || active[0].State != Begun || active[1].State != Prepared || active[0].Memory != 9 || active[1].Memory != 7 {
		t.Errorf("active: %+v, %v", active, err)
	}
	if first, err := l.EndAttempt(a.ID, Done, &runner.Ending{Exit: 1}); err != nil || !first {
		t.Errorf("the first result: %v, %v", first, err)
	}
	if first, err := l.EndAttempt(a.ID, Done, &runner.Ending{}); err != nil || first {
		t.Errorf("a second result was accepted: %v, %v", first, err)
	}
	if first, err := l.EndAttempt(b.ID, Lost, nil); err != nil || !first {
		t.Errorf("the result of an attempt that was never begun: %v, %v", first, err)
	}
	must(t, errors.Join(l.BeginAttempt(b.ID, 8), l.LimitAttempt(a.ID, 10))) // too late, and without effect
	all, err := l.Attempts(task.ID, "n")
	if err != nil || len(all) != 2 || all[0].Ending == nil || all[0].Ending.Exit != 1 || all[0].Memory != 9 || all[1].Memory != 7 || all[1].State != Lost || all[1].Ending != nil {
		t.Errorf("attempts: %+v, %v", all, err)
	}
	if measured, err := l.Measured("p", "n", "", 5); err != nil || len(measured) != 1 || measured[0].ID != a.ID {
		t.Errorf("measured: %+v, %v", measured, err)
	}
}

func TestRuns(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	task, _, err := l.NewTask(api.Request{})
	must(t, err)
	ran := func(project, name, worker string, state AttemptState) {
		a, err := l.NewAttempt(Attempt{Task: task.ID, Project: project, Name: name, Worker: worker}, false)
		must(t, err)
		_, err = l.EndAttempt(a.ID, state, &runner.Ending{})
		must(t, err)
	}
	ran("p", "n", "a", Lost) // 1, which says nothing about the caches
	ran("p", "n", "a", Done) // 2
	ran("p", "other", "b", Done)
	ran("other", "n", "b", Done)
	ran("p", "n", "a", Done) // 5
	ran("p", "n", "b", Done) // 6
	ran("p", "n", "a", Done) // 7
	ran("p", "n", "b", Done) // 8
	for _, c := range []struct {
		first bool
		limit int
		want  []int64
	}{{true, 5, []int64{6, 2}}, {false, 5, []int64{8, 7, 5}}, {false, 2, []int64{8, 7}}} {
		runs, err := l.Runs("p", "n", c.first, c.limit)
		must(t, err)
		var got []int64
		for _, r := range runs {
			got = append(got, r.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("first %v, at most %d: %v, want %v", c.first, c.limit, got, c.want)
		}
	}
}

func TestUnusedEnvironments(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	for i, id := range []string{"a", "b", "c", "d"} {
		must(t, l.UseEnvironment("w", id))
		_, err := l.db.Exec("UPDATE environments SET used = ? WHERE id = ?", 1000+i, id)
		must(t, err)
	}
	must(t, l.UseEnvironment("other", "z"))
	for _, c := range []struct {
		since int64
		keep  int
		want  []string
	}{{0, 10, nil}, {1002, 10, []string{"a", "b"}}, {0, 1, []string{"a", "b", "c"}}} {
		got, err := l.Unused("w", time.Unix(c.since, 0), c.keep)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("not used since %d or beyond %d: %v, %v; want %v", c.since, c.keep, got, err, c.want)
		}
	}
}

func TestNothingGoesOnForATaskThatIsOver(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	over, _, err := l.NewTask(api.Request{Key: "a"})
	must(t, err)
	other, _, err := l.NewTask(api.Request{Key: "b"})
	must(t, err)
	next := func(task int64) Attempt {
		a, err := l.NewAttempt(Attempt{Task: task, Name: "n", Step: "s", Worker: "w"}, false)
		must(t, err)
		return a
	}
	done, begun, prepared, still := next(over.ID), next(over.ID), next(over.ID), next(other.ID)
	must(t, l.BeginAttempt(begun.ID, 1))
	_, err = l.EndAttempt(done.ID, Done, &runner.Ending{})
	must(t, err)
	over.State = api.Canceled
	open, err := l.EndTask(over)
	if err != nil || len(open) != 2 || open[0].ID != begun.ID || open[1].ID != prepared.ID {
		t.Errorf("attempts that had no result: %+v, %v", open, err)
	}
	if active, err := l.Active("w"); err != nil || len(active) != 1 || active[0].ID != still.ID {
		t.Errorf("active: %+v, %v", active, err)
	}
	all, err := l.Attempts(over.ID, "n")
	if err != nil || len(all) != 3 || all[0].State != Done || all[1].State != Lost || all[2].State != Lost {
		t.Errorf("attempts: %+v, %v", all, err)
	}
}

// What an attempt on a machine that will not answer again has done is not known, except that one
// which was not begun has done nothing.
func TestSetMeasured(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	w := Worker{Name: "a", Engine: "one", Speed: 1, Said: Said{Labels: []string{"home"}}}
	must(t, l.SetWorker(w))
	w.Speed, w.MeasuredBy, w.Virtual = 2.5, "runner-2", 3<<30
	must(t, l.SetMeasured(w))
	must(t, l.SetMeasured(Worker{Name: "a", Engine: "another", Speed: 9}))
	must(t, l.SetMeasured(Worker{Name: "b", Engine: "one", Speed: 9}))
	if all, err := l.Workers(); err != nil || len(all) != 1 || all[0].Speed != 2.5 || all[0].MeasuredBy != "runner-2" || all[0].Virtual != 3<<30 || !all[0].Said.Equal(w.Said) {
		t.Errorf("the workers are %+v, %v", all, err)
	}
}

func TestAWorkerThatIsRemoved(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	task, _, err := l.NewTask(api.Request{})
	must(t, err)
	must(t, l.SetWorker(Worker{Name: "w"}))
	must(t, l.SetWorker(Worker{Name: "other"}))
	next := func(worker string) Attempt {
		a, err := l.NewAttempt(Attempt{Task: task.ID, Name: "n", Worker: worker}, false)
		must(t, err)
		return a
	}
	done, begun, prepared, elsewhere := next("w"), next("w"), next("w"), next("other")
	_, err = l.EndAttempt(done.ID, Done, &runner.Ending{Exit: 3})
	must(t, err)
	must(t, errors.Join(l.BeginAttempt(begun.ID, 1), l.UseEnvironment("w", "e")))
	if a, err := l.Going(task.ID); err != nil || a.Worker != "other" {
		t.Errorf("its last attempt is %+v, %v", a, err)
	}
	must(t, l.RemoveWorker("w"))
	all, err := l.Attempts(task.ID, "n")
	if err != nil || len(all) != 4 || all[0].ID != done.ID || all[0].Ending.Exit != 3 || all[1].State != Lost || all[1].Ending == nil || !all[1].Ending.Network.Used() ||
		all[2].ID != prepared.ID || all[2].State != Lost || all[2].Ending != nil || all[3].ID != elsewhere.ID || all[3].State != Prepared {
		t.Errorf("attempts: %+v, %v", all, err)
	}
	if known, err := l.HasEnvironment("w", "e"); err != nil || known {
		t.Errorf("its environment is known: %v, %v", known, err)
	}
	if left, err := l.Workers(); err != nil || len(left) != 1 || left[0].Name != "other" {
		t.Errorf("workers: %+v, %v", left, err)
	}
}

func TestTasksThatAreListed(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	for i := range 5 {
		task, _, err := l.NewTask(api.Request{Key: fmt.Sprint(i)})
		must(t, err)
		if i > 0 {
			task.State = api.Succeeded
			_, err := l.EndTask(task)
			must(t, err)
		}
	}
	all, err := l.Tasks(2)
	if err != nil || len(all) != 3 || all[0].ID != 5 || all[1].ID != 4 || all[2].State != api.Waiting {
		t.Errorf("listed: %+v, %v", all, err)
	}
}

func TestSlots(t *testing.T) {
	l, err := Open(filepath.Join(t.TempDir(), "db"))
	must(t, err)
	defer l.Close()
	task, _, err := l.NewTask(api.Request{})
	must(t, err)
	next := func(name string, want int) Attempt {
		t.Helper()
		a, err := l.NewAttempt(Attempt{Task: task.ID, Project: "p", Name: name, Worker: "w"}, true)
		must(t, err)
		if a.Slot != want {
			t.Errorf("%s got %d, want %d", name, a.Slot, want)
		}
		return a
	}
	end := func(a Attempt) {
		t.Helper()
		_, err := l.EndAttempt(a.ID, Done, &runner.Ending{})
		must(t, err)
	}
	tests, types, lint := next("tests", 1), next("types", 2), next("lint", 3)
	end(types)
	end(tests)
	types = next("types", 2) // where its cache is
	end(lint)
	other := next("other", 1)
	next("lint", 3)
	next("more", 4)
	end(other)
	end(types)
	next("new", 1)
	next("types", 2)
	for _, a := range []Attempt{{Project: "q", Worker: "w"}, {Project: "p", Worker: "v"}} {
		a.Task = task.ID
		if a, err := l.NewAttempt(a, true); err != nil || a.Slot != 1 {
			t.Errorf("another project or worker got %d, %v", a.Slot, err)
		}
	}
	all, err := l.Attempts(task.ID, "types")
	if err != nil || len(all) != 3 || all[2].Slot != 2 {
		t.Errorf("attempts: %+v, %v", all, err)
	}
}
