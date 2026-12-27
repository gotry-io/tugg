package coordinator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/runner"
)

func TestJudgeAttempts(t *testing.T) {
	const all = 8 << 30
	done := func(e runner.Ending) ledger.Attempt {
		return ledger.Attempt{State: ledger.Done, Memory: 1 << 30, Ending: &e}
	}
	lost := func(n runner.Network) ledger.Attempt {
		return ledger.Attempt{State: ledger.Lost, Ending: &runner.Ending{Network: n}}
	}
	notStarted := ledger.Attempt{State: ledger.Lost}
	used, unknown := runner.Network{Packets: 1, First: "192.0.2.1"}, runner.Network{Unwatched: "x"}
	for name, c := range map[string]struct {
		attempts []ledger.Attempt
		change   func(*plan)
		want     string // result, again, everything, resend, carry on, interrupted
	}{
		"nothing yet":                      {nil, nil, "again"},
		"success":                          {[]ledger.Attempt{done(runner.Ending{})}, nil, "result"},
		"failure":                          {[]ledger.Attempt{done(runner.Ending{Exit: 1})}, nil, "result"},
		"in progress":                      {[]ledger.Attempt{{State: ledger.Begun}}, nil, "carry on"},
		"in preparation":                   {[]ledger.Attempt{{State: ledger.Prepared}}, nil, "carry on"},
		"interrupted":                      {[]ledger.Attempt{lost(runner.Network{})}, nil, "again"},
		"interrupted three times":          {[]ledger.Attempt{lost(runner.Network{}), notStarted, lost(runner.Network{})}, nil, "interrupted"},
		"interrupted before its start":     {[]ledger.Attempt{notStarted}, nil, "again"},
		"interrupted after a packet":       {[]ledger.Attempt{lost(used)}, nil, "interrupted"},
		"interrupted, network unknown":     {[]ledger.Attempt{lost(unknown)}, nil, "interrupted"},
		"the same, but repeatable":         {[]ledger.Attempt{lost(used)}, func(p *plan) { p.repeatable = true }, "again"},
		"repeatable, but three times":      {[]ledger.Attempt{lost(used), lost(used), lost(used)}, func(p *plan) { p.repeatable = true }, "interrupted"},
		"success after an interruption":    {[]ledger.Attempt{lost(runner.Network{}), done(runner.Ending{})}, nil, "result"},
		"more memory than expected":        {[]ledger.Attempt{done(runner.Ending{Memory: 1})}, nil, "everything"},
		"the same after a packet":          {[]ledger.Attempt{done(runner.Ending{Memory: 1, Network: used})}, nil, "result"},
		"more memory than declared":        {[]ledger.Attempt{done(runner.Ending{Memory: 1})}, func(p *plan) { p.settings.Memory = 1 << 30 }, "result"},
		"more memory than there is":        {[]ledger.Attempt{{State: ledger.Done, Memory: all, Ending: &runner.Ending{Memory: 1}}}, nil, "result"},
		"damaged files":                    {[]ledger.Attempt{done(runner.Ending{Damaged: []string{"x"}})}, nil, "resend"},
		"stopped while files are resent":   {[]ledger.Attempt{done(runner.Ending{Damaged: []string{"x"}}), {State: ledger.Prepared}}, nil, "carry on, resend"},
		"files damaged again and again":    {[]ledger.Attempt{done(runner.Ending{Damaged: []string{"x"}}), done(runner.Ending{Damaged: []string{"x"}}), done(runner.Ending{Damaged: []string{"x"}})}, nil, "result"},
		"environment made and disappeared": {[]ledger.Attempt{done(runner.Ending{})}, func(p *plan) { p.keep = "e" }, "again"},
		"environment that cannot be made":  {[]ledger.Attempt{done(runner.Ending{Exit: 1})}, func(p *plan) { p.keep = "e" }, "result"},
	} {
		p := plan{worker: &worker{Worker: ledger.Worker{Memory: all}}}
		if c.change != nil {
			c.change(&p)
		}
		v, err := judgeAttempts(c.attempts, p)
		got := "again"
		switch {
		case errors.As(err, &interrupted{}):
			got = "interrupted"
		case err != nil:
			got = err.Error()
		case v.carryOn != nil && v.again != nil:
			got = "carry on, resend"
		case v.carryOn != nil:
			got = "carry on"
		case v.ending != nil:
			got = "result"
		case v.again != nil:
			got = "resend"
		case v.everything:
			got = "everything"
		}
		if got != c.want {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
}

// Whatever a record says that is not a success must not become one.
func TestJudge(t *testing.T) {
	task := &task{request: api.Request{Step: runner.Step{TimeLimit: time.Minute}}}
	for _, c := range []struct {
		ending runner.Ending
		want   api.State
		says   string
	}{
		{runner.Ending{}, api.Succeeded, ""},
		{runner.Ending{Exit: 3}, api.Failed, "exit code 3"},
		{runner.Ending{Exit: 137, Limit: runner.Time}, api.Failed, "time limit of 1m"},
		{runner.Ending{Limit: runner.Time}, api.Failed, "time limit"},
		{runner.Ending{Limit: runner.Disk}, api.Failed, "5 GB"},
		{runner.Ending{Memory: 2}, api.Failed, "2 of its processes"},
		{runner.Ending{Missing: []string{"dist/**"}}, api.Failed, "dist/**"},
		{runner.Ending{Problem: "no such user"}, api.Unable, "no such user"},
		{runner.Ending{Damaged: []string{"x"}}, api.Unable, "damaged"},
	} {
		var r api.Task
		task.judge(&r, &c.ending)
		if r.State != c.want || !strings.Contains(r.Reason, c.says) || (r.Reason == "") != (c.want == api.Succeeded) {
			t.Errorf("%+v is judged as %s: %q", c.ending, r.State, r.Reason)
		}
	}
}

func TestExpect(t *testing.T) {
	run := func(held, peak int64, busy float64, killed int64, packets int64) ledger.Attempt {
		return ledger.Attempt{Ending: &runner.Ending{Memory: killed, Network: runner.Network{Packets: packets}, Usage: runner.Usage{Held: held << 20, Peak: peak << 20, Processors: busy}}}
	}
	for name, c := range map[string]struct {
		runs   []ledger.Attempt
		memory int64
		cpus   int
		want   need
	}{
		"unknown":               {nil, 0, 0, need{}},
		"unknown, declared":     {nil, 6 << 30, 3, need{6 << 30, 3}},
		"measured":              {[]ledger.Attempt{run(1000, 5000, 3.2, 0, 0), run(500, 900, 1, 0, 0)}, 0, 0, need{(1200 + 256) << 20, 4}},
		"small":                 {[]ledger.Attempt{run(2, 5, 0.1, 0, 0)}, 0, 0, need{256 << 20, 1}},
		"used the network":      {[]ledger.Attempt{run(1000, 5000, 1, 0, 9)}, 0, 0, need{6000 << 20, 1}},
		"ran out of memory":     {[]ledger.Attempt{run(1000, 1000, 1, 1, 0)}, 0, 0, need{}},
		"fewer than declared":   {[]ledger.Attempt{run(1000, 2000, 1.5, 0, 0)}, 6 << 30, 8, need{6 << 30, 2}},
		"not more than allowed": {[]ledger.Attempt{run(1000, 2000, 7, 0, 0)}, 0, 2, need{(1200 + 256) << 20, 2}},
	} {
		if got := expect(c.runs, c.memory, c.cpus); got != c.want {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestRoom(t *testing.T) {
	r := newRoom(10, 4)
	nobody := func() {}
	claim := func(n need) (share, func()) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		s, release, err := r.claim(ctx, n, nobody)
		if err != nil {
			t.Fatal(err)
		}
		return s, release
	}
	a, releaseA := claim(need{4, 2})
	b, releaseB := claim(need{4, 1})
	if a.memory != 4 || !slices.Equal(a.processors, []int{0, 1}) || !slices.Equal(b.processors, []int{2}) {
		t.Errorf("got %+v and %+v", a, b)
	}
	// A step that nobody has measured waits until it is alone. A small one behind it does not
	// pass it.
	order := make(chan string, 2)
	releases := make(chan func(), 2)
	for name, n := range map[string]need{"all": {0, 0}} {
		go func() {
			s, release, err := r.claim(t.Context(), n, func() { order <- "waiting" })
			if err != nil || s.memory != 10 || len(s.processors) != 4 {
				t.Errorf("%s got %+v, %v", name, s, err)
			}
			order <- name
			releases <- release
		}()
	}
	if got := <-order; got != "waiting" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeoutCause(t.Context(), 50*time.Millisecond, errCanceled)
	defer cancel()
	if _, _, err := r.claim(ctx, need{1, 1}, nobody); !errors.Is(err, errCanceled) {
		t.Errorf("a small step passed a large one that waits: %v", err)
	}
	releaseA()
	releaseA() // counts once
	select {
	case got := <-order:
		t.Fatalf("%s while another step still ran", got)
	case <-time.After(50 * time.Millisecond):
	}
	releaseB()
	if got := <-order; got != "all" {
		t.Fatal(got)
	}
	(<-releases)()
	// More than there is becomes all there is.
	_, release := claim(need{99, 99})
	release()
	release = r.occupy(9)
	if _, _, err := r.claim(ctx, need{2, 1}, nobody); err == nil {
		t.Error("the memory of a step from before a restart was given away")
	}
	release()
	if s, _ := claim(need{10, 1}); s.memory != 10 {
		t.Errorf("got %+v", s)
	}
}

func TestJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1")
	j, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	add := func(e entry, text string) {
		t.Helper()
		if err := j.add(e, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	add(entry{Kind: api.EventNote}, "note")
	add(entry{Kind: api.EventOutput, Attempt: 4, Position: "1:1"}, "line\n")
	add(entry{Kind: api.EventError, Attempt: 4, Position: "1:2"}, "{\"kind\":\"end\"}\n\xff\x00\n")
	complete, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	add(entry{Kind: api.EventOutput, Attempt: 4, Position: "1:3"}, "cut")
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const want = "note:note out:line\n err:{\"kind\":\"end\"}\n\xff\x00\n "
	// A coordinator that is killed leaves the last entry cut off anywhere.
	for cut := len(complete); cut < len(whole); cut++ {
		if err := os.WriteFile(path, whole[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		again, err := openJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		if again.from(4) != "1:2" || again.from(5) != "" {
			t.Fatalf("cut at %d, the log goes on from %q", cut, again.from(4))
		}
		if err := again.add(entry{Kind: api.EventNote}, []byte("new")); err != nil {
			t.Fatal(err)
		}
		again.end()
		var got bytes.Buffer
		if err := follow(t.Context(), path, again, func(e api.Event) error { fmt.Fprintf(&got, "%s:%s ", e.Kind, e.Text); return nil }); err != nil {
			t.Fatal(err)
		}
		if got.String() != want+"note:new " {
			t.Fatalf("cut at %d, the journal has %q", cut, got.String())
		}
		again.file.Close()
	}
}

func TestFollowAJournalThatGrows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1")
	j, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	const lines = 2000
	go func() {
		for i := range lines {
			if err := j.add(entry{Kind: api.EventOutput, Attempt: 1}, fmt.Appendf(nil, "%d", i)); err != nil {
				t.Error(err)
			}
		}
		j.end()
	}()
	n := 0
	if err := follow(t.Context(), path, j, func(e api.Event) error {
		if string(e.Text) != fmt.Sprint(n) {
			return fmt.Errorf("%s came after %d", e.Text, n-1)
		}
		n++
		return nil
	}); err != nil || n != lines {
		t.Errorf("%d lines, %v", n, err)
	}
}

// away is a coordinator whose worker does not answer.
func away(t *testing.T, dir string) *Coordinator {
	t.Helper()
	c, err := Open(Options{
		Dir:     dir,
		Connect: func(context.Context, ledger.Worker) (engine.Engine, error) { return nil, errors.New("nobody is there") },
		Runner:  func(string) ([]byte, error) { return []byte("a program"), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func withWorker(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	l, err := ledger.Open(filepath.Join(dir, "records.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(l.SetWorker(ledger.Worker{Name: "w", Memory: 1 << 30, Processors: 1}), l.Close()); err != nil {
		t.Fatal(err)
	}
	return dir
}

func ask(key string) api.Request {
	return api.Request{
		Key: key, Project: "/p", Name: "p", Command: "true", Environment: api.Environment{Image: "x"},
		Step: runner.Step{Command: []string{"true"}, TimeLimit: time.Minute, LogLimit: 1 << 20},
	}
}

func TestARequestThatComesTwice(t *testing.T) {
	c := away(t, withWorker(t))
	defer c.Close()
	one, err := c.Submit(ask("a"))
	if err != nil {
		t.Fatal(err)
	}
	if two, err := c.Submit(ask("a")); err != nil || two.ID != one.ID {
		t.Errorf("the second time it is %+v, %v", two, err)
	}
	if other, err := c.Submit(ask("b")); err != nil || other.ID == one.ID {
		t.Errorf("another request is %+v, %v", other, err)
	}
	if _, err := c.Submit(ask("")); err == nil {
		t.Error("a request without a key was accepted")
	}
}

// A coordinator can be killed right after it has promised to cancel a task.
func TestCanceledBeforeTheCoordinatorWasKilled(t *testing.T) {
	dir := withWorker(t)
	c := away(t, dir)
	task, err := c.Submit(ask("a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(c.ledger.CancelTask(task.ID), c.Close()); err != nil { // and no more than that
		t.Fatal(err)
	}
	c = away(t, dir)
	defer c.Close()
	for range 200 {
		if task, err = c.ledger.Task(task.ID); err != nil || task.State.Ended() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || task.State != api.Canceled {
		t.Errorf("the task is %s, %v", task.State, err)
	}
}

// A disk can be full while files arrive. Who sends them has to see that, and not a connection
// that breaks, after which the same would be sent again and again.
func TestFilesThatCannotBeKept(t *testing.T) {
	c := away(t, withWorker(t))
	defer c.Close()
	dir, err := os.MkdirTemp("", "tugg") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: c.Handler()}
	go func() { _ = server.Serve(l) }()
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return net.Dial("unix", l.Addr().String())
	}}}
	wrong := `{"sum":"` + strings.Repeat("0", 64) + `","size":4}` + "\ntext"
	for range 20 {
		answer, err := client.Post("http://tugg"+api.PathFiles, "", io.MultiReader(strings.NewReader(wrong), bytes.NewReader(make([]byte, 20<<20))))
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		if err != nil || answer.StatusCode != http.StatusBadRequest || !strings.Contains(string(text), "checksum") {
			t.Fatalf("the answer is %s, %s, %v", answer.Status, text, err)
		}
	}
}
