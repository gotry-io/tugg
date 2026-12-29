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
		want     string // result, again, resend, carry on, interrupted, or an error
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
		"more memory than there was":       {[]ledger.Attempt{done(runner.Ending{Memory: 1})}, nil, "it ran out of memory with 1 GB, because other steps had the rest. The setting memory in tugg.toml says how much a command needs, and then it always has that"},
		"more memory than there is":        {[]ledger.Attempt{{State: ledger.Done, Memory: all, Ending: &runner.Ending{Memory: 1}}}, nil, "it ran out of memory with 8 GB, which is all that w can give it"},
		"more memory, for an environment":  {[]ledger.Attempt{done(runner.Ending{Memory: 1})}, func(p *plan) { p.keep, p.name = "e", "install: x" }, "the environment cannot be made: install: x ran out of memory with 1 GB, because other steps had the rest"},
		"more memory than declared":        {[]ledger.Attempt{done(runner.Ending{Memory: 1})}, func(p *plan) { p.settings.Memory = 1 << 30 }, "result"},
		"damaged files":                    {[]ledger.Attempt{done(runner.Ending{Damaged: []string{"x"}})}, nil, "resend"},
		"stopped while files are resent":   {[]ledger.Attempt{done(runner.Ending{Damaged: []string{"x"}}), {State: ledger.Prepared}}, nil, "carry on, resend"},
		"files damaged again and again":    {[]ledger.Attempt{done(runner.Ending{Damaged: []string{"x"}}), done(runner.Ending{Damaged: []string{"x"}}), done(runner.Ending{Damaged: []string{"x"}})}, nil, "result"},
		"environment made and disappeared": {[]ledger.Attempt{done(runner.Ending{})}, func(p *plan) { p.keep = "e" }, "again"},
		"environment that cannot be made":  {[]ledger.Attempt{done(runner.Ending{Exit: 1})}, func(p *plan) { p.keep = "e" }, "result"},
	} {
		p := plan{worker: alone(t, all, 1)}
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
		}
		if got != c.want {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
}

func TestUsedNetwork(t *testing.T) {
	for want, n := range map[string]runner.Network{
		"after it had used the network (192.0.2.1)":                                     {Packets: 1, First: "192.0.2.1"},
		"after it had used the network (a.example.com, b.example.com)":                  {Packets: 9, First: "192.0.2.1", Names: []string{"a.example.com", "b.example.com"}},
		"after it had used the network (a.example.com, b.example.com, tmp and others)":  {Packets: 9, Names: []string{"a.example.com", "b.example.com", "tmp", "c.example.com"}},
		"and it is not known whether it had used the network (it could not be watched)": {Unwatched: "it could not be watched"},
	} {
		if got := usedNetwork(n); got != want {
			t.Errorf("got %q, want %q", got, want)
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
	// A run of a minute that held so many MB, kept so many processors busy, and had a limit in which
	// so many processes were ended.
	run := func(held int64, busy float64, limit, killed int64) ledger.Attempt {
		return ledger.Attempt{Memory: limit << 20, Ending: &runner.Ending{Memory: killed, Usage: runner.Usage{Held: held << 20, Duration: time.Minute, Processor: time.Duration(busy * float64(time.Minute))}}}
	}
	for name, c := range map[string]struct {
		runs   []ledger.Attempt
		memory int64
		cpus   int
		want   need
	}{
		"unknown":               {nil, 0, 0, need{memory: 1 << 30, declared: false, processors: 1}},
		"unknown, declared":     {nil, 6 << 30, 3, need{memory: 6 << 30, declared: true, processors: 3}},
		"measured":              {[]ledger.Attempt{run(1000, 2.6, 5000, 0), run(500, 1, 5000, 0)}, 0, 0, need{memory: 1200 << 20, declared: false, processors: 3}},
		"small":                 {[]ledger.Attempt{run(2, 0.1, 5000, 0)}, 0, 0, need{memory: 256 << 20, declared: false, processors: 1}},
		"ran out of memory":     {[]ledger.Attempt{run(1000, 1.6, 2000, 1), run(500, 1, 5000, 0)}, 0, 0, need{memory: 2400 << 20, declared: false, processors: 2}},
		"very short":            {[]ledger.Attempt{{Ending: &runner.Ending{Usage: runner.Usage{Held: 500 << 20, Duration: 5 * time.Millisecond, Processor: 9 * time.Millisecond}}}}, 0, 0, need{memory: 600 << 20, declared: false, processors: 1}},
		"never came to run":     {[]ledger.Attempt{{Memory: 1 << 30, Ending: &runner.Ending{Problem: "x"}}}, 0, 0, need{memory: 1 << 30, declared: false, processors: 1}},
		"declared":              {[]ledger.Attempt{run(1000, 1.6, 5000, 0)}, 6 << 30, 8, need{memory: 6 << 30, declared: true, processors: 2}},
		"not more than allowed": {[]ledger.Attempt{run(1000, 7, 5000, 0)}, 0, 2, need{memory: 1200 << 20, declared: false, processors: 2}},
	} {
		got := expect(c.runs, api.Settings{Memory: c.memory, CPUs: c.cpus})
		if (got.memory-c.want.memory)>>20 != 0 || got.declared != c.want.declared || got.processors != c.want.processors {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

// alone is a worker whose engine nobody asks anything.
func alone(t *testing.T, memory int64, processors int) *worker {
	c := &Coordinator{ctx: t.Context()}
	return newWorker(c, ledger.Worker{Name: "w", UsualMemory: memory, UsualProcessors: processors})
}

func TestRoom(t *testing.T) {
	const gb = 1 << 30
	w := alone(t, 10*gb, 4)
	r := w.room
	nobody := func() {}
	declared := func(memory int64, processors int) need {
		return need{memory: memory * gb, declared: true, processors: processors}
	}
	get := func(n need) *claim {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c := &claim{wants: w}
		if err := r.claim(ctx, c, n, time.Minute, nobody); err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, b := get(declared(4, 2)), get(declared(4, 1))
	if r.has(a) != 4*gb || !slices.Equal(a.share.processors, []int{0, 1}) || !slices.Equal(a.share.spare, []int{2, 3}) ||
		!slices.Equal(b.share.processors, []int{2}) || !slices.Equal(b.share.spare, []int{3}) {
		t.Errorf("got %+v and %+v", a.share, b.share)
	}
	// A large step waits until there is room for it. A small one behind it does not pass it.
	order := make(chan string, 2)
	large := &claim{wants: w}
	go func() {
		if err := r.claim(t.Context(), large, declared(10, 0), time.Minute, func() { order <- "waiting" }); err != nil || r.has(large) != 10*gb || len(large.share.processors) != 4 {
			t.Errorf("got %+v, %v", large.share, err)
		}
		order <- "large"
	}()
	if got := <-order; got != "waiting" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeoutCause(t.Context(), 50*time.Millisecond, errCanceled)
	defer cancel()
	if err := r.claim(ctx, &claim{wants: w}, declared(1, 1), 0, nobody); !errors.Is(err, errCanceled) {
		t.Errorf("a small step passed a large one that waits: %v", err)
	}
	r.release(a)
	r.release(a) // counts once
	select {
	case got := <-order:
		t.Fatalf("%s while another step still ran", got)
	case <-time.After(50 * time.Millisecond):
	}
	if r.close() {
		t.Error("it can be closed while steps run")
	}
	r.release(b)
	if got := <-order; got != "large" {
		t.Fatal(got)
	}
	r.release(large)
	r.release(get(declared(10, 99))) // more processors than there are become all there are
	before := &claim{wants: w}
	r.occupy(before, need{memory: 9 * gb}, 0, 9*gb, false)
	if err := r.claim(ctx, &claim{wants: w}, declared(2, 1), 0, nobody); err == nil {
		t.Error("the memory of a step from before a restart was given away")
	}
	r.release(before)
	r.release(get(declared(10, 1)))
	limited := &claim{wants: w, most: 3}
	if err := r.claim(t.Context(), limited, declared(1, 2), 0, nobody); err != nil || !slices.Equal(limited.share.spare, []int{2}) {
		t.Errorf("with a limit of 3, it got %+v, %v", limited.share, err)
	}
	r.release(limited)
	if !r.close() || r.expect(&claim{}) {
		t.Error("an empty one cannot be closed, or takes steps then")
	}
}

// Nothing records how much a step has while it only gets its files. So after a restart, others can have
// some of what its record says.
func TestAStepThatHadNotBegunAtARestart(t *testing.T) {
	const gb = 1 << 30
	w := alone(t, 10*gb, 4)
	w.room.background = func(func(context.Context)) {} // nobody divides it again meanwhile
	c, other := &claim{wants: w}, &claim{wants: w}
	w.room.occupy(other, need{memory: gb}, time.Hour, 9*gb, true)
	w.room.occupy(c, need{memory: gb}, time.Hour, 10*gb, false)
	if begins := w.room.begin(c).Limit; begins != gb {
		t.Errorf("it begins with %.1f of 10 GB, while another one has 9", float64(begins)/gb)
	}
}

// What nobody keeps is lent, in equal parts, to those that have not said what they need.
func TestShares(t *testing.T) {
	const gb = 1 << 30
	mac := alone(t, 8*gb, 8) // containers have 8 GB of the 18 that the Mac gives
	account, other := alone(t, 18*gb, 8), alone(t, 18*gb, 8)
	account.share(mac)
	other.share(mac)
	give([]*worker{mac, account, other}, ledger.Said{})
	step := func(w *worker, keeps, held int64, declared bool) *claim {
		return &claim{wants: w, need: need{memory: keeps * gb, declared: declared, processors: 1}, held: held * gb}
	}
	const more = moreMemory
	for name, c := range map[string]struct {
		claims []*claim
		want   []int64
	}{
		"one has all":                            {[]*claim{step(account, 1, 0, false)}, []int64{18 * gb}},
		"one container has all of the engine":    {[]*claim{step(mac, 1, 0, false)}, []int64{8 * gb}},
		"what is declared is neither more":       {[]*claim{step(mac, 2, 0, true)}, []int64{2 * gb}},
		"nor less":                               {[]*claim{step(mac, 2, 0, true), step(mac, 1, 3, false)}, []int64{2 * gb, 6 * gb}},
		"half for each":                          {[]*claim{step(mac, 1, 0, false), step(mac, 1, 0, false)}, []int64{4 * gb, 4 * gb}},
		"one uses more":                          {[]*claim{step(mac, 1, 4, false), step(mac, 1, 0, false)}, []int64{4*gb + more + (3*gb-more)/2, 1*gb + (3*gb-more)/2}},
		"the accounts get what containers leave": {[]*claim{step(mac, 1, 0, false), step(account, 1, 0, false), step(other, 1, 0, false)}, []int64{6 * gb, 6 * gb, 6 * gb}},
		"the engine has less than the others":    {[]*claim{step(mac, 5, 0, false), step(mac, 1, 0, false), step(account, 1, 0, false)}, []int64{6 * gb, 2 * gb, 10 * gb}},
		"too much for the engine":                {[]*claim{step(mac, 5, 0, false), step(mac, 4, 0, true)}, nil},
		"too much for the Mac":                   {[]*claim{step(account, 9, 9, false), step(other, 1, 9, false)}, nil},
		"nobody keeps more than there is":        {[]*claim{step(account, 1, 18, false)}, []int64{18 * gb}},
	} {
		got := mac.room.shares(c.claims)
		if (got == nil) != (c.want == nil) {
			t.Errorf("%s: got %v", name, got)
			continue
		}
		for i, want := range c.want {
			if share := got[c.claims[i]]; share != want {
				t.Errorf("%s: number %d has %.2f GB, want %.2f", name, i, float64(share)/gb, float64(want)/gb)
			}
		}
	}
}

func TestWhenThereIsRoom(t *testing.T) {
	const gb = 1 << 30
	w := alone(t, 10*gb, 4)
	r := w.room
	for _, c := range []struct {
		n     need
		takes time.Duration
	}{{need{memory: 4 * gb, declared: true, processors: 1}, 3 * time.Minute}, {need{memory: 5 * gb, declared: false, processors: 1}, time.Minute}} { // the second one is lent the rest
		if err := r.claim(t.Context(), &claim{wants: w}, c.n, c.takes, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	other := &claim{wants: w, need: need{memory: gb, declared: false, processors: 1}, takes: 10 * time.Minute}
	for name, c := range map[string]struct {
		n     need
		ahead []*claim
		want  time.Duration
	}{
		"it fits":                        {need{memory: gb, declared: false, processors: 2}, nil, 0},
		"after the short one":            {need{memory: 5 * gb, declared: false, processors: 1}, nil, time.Minute},
		"after both":                     {need{memory: 10 * gb, declared: false, processors: 0}, nil, 3 * time.Minute},
		"one before it takes the place":  {need{memory: gb, declared: false, processors: 1}, []*claim{other}, time.Minute},
		"after both and one before that": {need{memory: 10 * gb, declared: false, processors: 0}, []*claim{other}, 13 * time.Minute},
	} {
		if got := r.when(w, c.n, c.ahead); (got-c.want).Abs() > time.Second || (got == 0) != (c.want == 0) {
			t.Errorf("%s: there is room in %v, want %v", name, got, c.want)
		}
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
		Connect: func(context.Context, ledger.Worker) (Machine, error) { return nil, errors.New("nobody is there") },
		Runner:  func(string, string) ([]byte, error) { return []byte("a program"), nil },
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
	if err := errors.Join(l.SetWorker(ledger.Worker{Name: "w", UsualMemory: 1 << 30, UsualProcessors: 1}), l.Close()); err != nil {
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
