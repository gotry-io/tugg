package enginetest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/runner"
)

// Outside is what somebody at the worker can do to an attempt, past tugg.
type Outside struct {
	Stop  func(ctx context.Context, attempt string) error // by asking it to end
	Start func(ctx context.Context, attempt string) error // a second time

	// Mac says that steps run on a Mac without a container. Then there is one attempt at a time,
	// nobody sees what goes over the network, and no step can write to the store, so somebody else
	// has to harm it.
	Mac  bool
	Harm func(ctx context.Context, volume, file string) error

	// Whole says that the machine has nothing but what is tugg's, so an attempt can get all rights over it.
	Whole bool

	// Alone says that each attempt has a machine for itself, which is deleted after it. Nothing has to be kept
	// from it there, and its limit of memory cannot change.
	Alone bool
}

// Test checks everything that needs no interruption of the engine. The engine belongs to the
// test: at the end, everything it lists is removed.
func Test(t *testing.T, e engine.Engine, outside Outside) {
	b := newBench(t, e, outside)
	t.Cleanup(func() { b.clean(t) })
	t.Run("rules", func(t *testing.T) {
		for name, test := range map[string]func(*bench, *testing.T){
			"endings":                       (*bench).endings,
			"no record without an end":      (*bench).stopped,
			"one attempt":                   (*bench).once,
			"an attempt that was removed":   (*bench).removed,
			"the log after a broken line":   (*bench).follow,
			"a long log":                    (*bench).longLog,
			"memory":                        (*bench).memory,
			"memory, with work left":        (*bench).starved,
			"another limit of memory":       (*bench).limited,
			"a limit that is hidden":        (*bench).told,
			"files":                         (*bench).placed,
			"files sent again":              (*bench).damaged,
			"outputs":                       (*bench).outputs,
			"a Git index":                   (*bench).index,
			"network":                       (*bench).network,
			"apart from the machine":        (*bench).apart,
			"keeping an environment":        (*bench).keep,
			"sizes":                         (*bench).weighed,
			"what a step uses":              (*bench).usage,
			"what a step uses now":          (*bench).measured,
			"errors of a talk":              (*bench).talkErrors,
			"what the worker does not have": (*bench).unknown,
			"caches":                        (*bench).caches,
			"what others have left":         (*bench).others,
			"containers of a step":          (*bench).containers,
		} {
			t.Run(name, func(t *testing.T) { b.parallel(t); test(b, t) })
		}
	})
	t.Run("an image from a registry", b.image)
	t.Run("an environment under another", b.under)
	t.Run("list and remove", b.listed) // the last one, it removes everything
}

// TestInterrupted checks what remains when the engine stops. The function interrupts it, in
// whichever way, and returns when it answers again.
func TestInterrupted(t *testing.T, e engine.Engine, outside Outside, interrupt func(t *testing.T)) {
	b := newBench(t, e, outside)
	done := b.try(t, "exit", "3")
	if end, _ := done.run(); end.Exit != 3 {
		t.Fatalf("before the interruption: %+v", end)
	}
	kept := b.try(t, "write")
	kept.step.Outputs = []string{"out/**"}
	if end, _ := kept.run(); !end.Succeeded() {
		t.Fatalf("before the interruption: %+v", end)
	}
	asleep, polite := b.try(t, "sleep"), b.try(t, "polite")
	using := b.try(t, "network", "udp", "nothing", "nothing", "nothing", "nothing", "nothing", "nothing", "nothing", "nothing")
	// On a Mac, the network counts as used unless it is closed.
	asleep.offline, polite.offline = b.outside.Mac, b.outside.Mac
	names := map[*trial]string{asleep: "sleeping", polite: "ending politely", using: "using the network"}
	together := [][]*trial{{asleep, polite, using}}
	if b.outside.Mac {
		together = [][]*trial{{asleep}, {polite}, {using}}
	}
	for _, some := range together {
		for _, c := range some {
			c.begin()
		}
		for _, c := range some {
			if c != using {
				c.ready()
			}
			for b.outside.Alone { // its machine takes some seconds, and before that there is nothing to note
				if _, network, _ := c.ending(); network != nil {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		time.Sleep(time.Second)

		interrupt(t)

		for _, c := range some {
			c.log()
			end, network, _ := c.ending()
			if end != nil {
				t.Errorf("an attempt that was %s was interrupted and has the record %+v", names[c], end)
			}
			if network == nil || network.Used() != (c == using) {
				t.Errorf("an attempt that was %s: the note about the network is %+v", names[c], network)
			}
		}
	}
	if end, _, _ := done.ending(); end == nil || end.Exit != 3 {
		t.Errorf("the record of an attempt that had ended is now %+v", end)
	}
	if end, _, outputs := kept.ending(); end == nil || !end.Succeeded() || outputs["out/a"] != "a" {
		t.Errorf("the record of an attempt that had succeeded is now %+v with %v", end, outputs)
	}
}

func (b *bench) endings(t *testing.T) {
	noAccount := `the image's user "nobody-has-this" cannot be used: /etc/passwd does not have it`
	if b.outside.Mac {
		noAccount = `the image's user "nobody-has-this" cannot be used: on a Mac, a step runs under the account that tugg has there`
	}
	if b.outside.Alone {
		noAccount = `the image's user "nobody-has-this" cannot be used: in a machine with macOS, a step runs under the account that tugg has made there`
	}
	for name, c := range map[string]struct {
		command []string
		limit   time.Duration
		want    runner.Ending
		says    string
	}{
		"success":          {command: []string{"./probe", "exit", "0"}},
		"failure":          {command: []string{"./probe", "exit", "3"}, want: runner.Ending{Exit: 3}},
		"signal":           {command: []string{"./probe", "signal"}, want: runner.Ending{Exit: 137}},
		"time limit":       {command: []string{"./probe", "sleep"}, limit: time.Second, want: runner.Ending{Exit: 137, Limit: runner.Time}},
		"process left":     {command: []string{"./probe", "orphan"}},
		"unknown command":  {command: []string{"nonsense"}, want: runner.Ending{Exit: 127}, says: "nonsense"},
		"not a program":    {command: []string{"./notes"}, want: runner.Ending{Exit: 126}, says: "notes"},
		"unknown account":  {command: []string{"./probe", "exit", "0"}, want: runner.Ending{Problem: noAccount}, says: "nobody-has-this"},
		"not enough space": {command: []string{"./probe", "exit", "0"}, want: runner.Ending{Limit: runner.Disk}},
	} {
		t.Run(name, func(t *testing.T) {
			b.parallel(t)
			trial := b.try(t)
			trial.add("notes", []byte("no program"), false)
			trial.step.Command = c.command
			if c.limit > 0 {
				trial.step.TimeLimit = c.limit
			}
			if name == "unknown account" {
				trial.step.User = "nobody-has-this"
			}
			if name == "not enough space" {
				trial.step.KeepFree = 1 << 60
			}
			end, log := trial.run()
			if end.Exit != c.want.Exit || end.Limit != c.want.Limit || end.Problem != c.want.Problem || end.Memory != 0 {
				t.Errorf("got %+v, want %+v\n%s", end, c.want, log)
			}
			if want := c.want.Exit == 0 && c.want.Limit == "" && c.want.Problem == ""; end.Succeeded() != want {
				t.Errorf("success is %v, want %v", end.Succeeded(), want)
			}
			if !strings.Contains(log, c.says) {
				t.Errorf("the log does not contain %q:\n%s", c.says, log)
			}
			if c.limit > 0 && end.Usage.Duration > c.limit+5*time.Second {
				t.Errorf("a limit of %v held after %v", c.limit, end.Usage.Duration)
			}
		})
	}
}

func (b *bench) stopped(t *testing.T) {
	c := b.try(t, "sleep")
	c.begin()
	c.ready()
	ctx, cancel := c.context()
	defer cancel()
	for range 2 {
		if err := b.engine.End(ctx, c.id); err != nil {
			t.Fatal(err)
		}
	}
	c.log()
	if end, _, _ := c.ending(); end != nil {
		t.Errorf("an attempt that was ended by force has the record %+v", end)
	}

	// The command answers by ending with success.
	c = b.try(t, "polite")
	c.begin()
	c.ready()
	if err := b.outside.Stop(ctx, c.id); err != nil {
		t.Fatal(err)
	}
	c.log()
	if end, _, _ := c.ending(); end != nil {
		t.Errorf("an attempt that somebody stopped has the record %+v", end)
	}

	if b.outside.Mac { // the command cannot ask the runner
		return
	}
	// A machine that shuts down can ask all processes at once to stop. Here the command asks
	// the runner, and ends with success in the same moment.
	for range 5 {
		c := b.try(t, "stop with the runner")
		c.begin()
		c.log()
		if end, _, _ := c.ending(); end != nil {
			t.Errorf("an attempt that was asked to stop has the record %+v", end)
		}
	}
}

func (b *bench) once(t *testing.T) {
	c := b.try(t, "count", "1", "1")
	before, log := c.run()
	c.begin() // twice more, after its end
	if again := c.log(); strings.Count(log, "line 0\n") != 1 || again != log {
		t.Errorf("the attempt ran again. Before:\n%s\nafter:\n%s", log, again)
	}
	ctx, cancel := c.context()
	defer cancel()
	if err := b.outside.Start(ctx, c.id); err != nil {
		t.Fatal(err)
	}
	if again := c.log(); strings.Count(again, "line 0\n") != 1 {
		t.Errorf("somebody started the container again, and the command ran a second time:\n%s", again)
	}
	if after, _, _ := c.ending(); after == nil || after.Usage != before.Usage {
		t.Errorf("the record was %+v and is %+v", before, after)
	}
}

// removed starts an attempt again after its container has disappeared. A coordinator does that
// when it cannot know whether the engine had started it.
func (b *bench) removed(t *testing.T) {
	c := b.try(t, "count", "1", "1")
	before, _ := c.run()
	ctx, cancel := c.context()
	defer cancel()
	remove := func(kind engine.Kind) {
		t.Helper()
		if err := b.engine.Remove(ctx, engine.Item{Kind: kind, ID: c.id}); err != nil {
			t.Fatal(err)
		}
	}
	remove(engine.KindAttempt)
	c.start(c.path)
	if log := c.log(); strings.Contains(log, "line 0") {
		t.Errorf("the command ran again:\n%s", log)
	}
	if after, _, _ := c.ending(); after == nil || after.Usage != before.Usage {
		t.Errorf("the record was %+v and is %+v", before, after)
	}

	// With its volume, everything is gone that was known of it.
	remove(engine.KindAttempt)
	remove(engine.KindVolume)
	c.start(c.path)
	c.log()
	if report, _ := c.report(); report.Delivered || report.Ending != nil || report.Network != nil {
		t.Errorf("without its volume, there is a report: %+v", report)
	}
}

// follow breaks the connection again and again, also in the middle of a burst of lines.
func (b *bench) follow(t *testing.T) {
	const lines, burst = 40000, 2000
	c := b.try(t, "count", strconv.Itoa(lines), strconv.Itoa(burst))
	c.begin()
	var output, errOutput strings.Builder
	var at engine.Position
	breaks, most := 0, 4001
	if b.outside.Mac { // its entries hold many lines
		most = 41
	}
	for connection := 1; ; connection++ {
		ctx, cancel := c.context()
		n := 0
		broken := errors.New("broken")
		err := b.engine.Follow(ctx, c.id, at, func(e engine.Entry) error {
			if e.Error {
				errOutput.Write(e.Text)
			} else {
				output.Write(e.Text)
			}
			at = e.After
			if n++; connection < 25 && n == 37*connection*connection%most+1 {
				return broken
			}
			return nil
		})
		cancel()
		if err == nil {
			break
		}
		if !errors.Is(err, broken) {
			t.Fatal(err)
		}
		breaks++
	}
	if breaks < 10 {
		t.Errorf("the connection broke only %d times", breaks)
	}
	var want, wantErr strings.Builder
	for i := range lines {
		fmt.Fprintln(&want, "line", i)
		if i%burst == burst-1 {
			fmt.Fprintln(&wantErr, "error", i)
		}
	}
	if output.String() != want.String() || errOutput.String() != wantErr.String() {
		t.Errorf("after %d breaks the log has %d and %d lines, want %d and %d, or another order",
			breaks, strings.Count(output.String(), "\n"), strings.Count(errOutput.String(), "\n"), lines, lines/burst)
	}
}

func (b *bench) longLog(t *testing.T) {
	const lines = 200000
	c := b.try(t, "count", strconv.Itoa(lines), strconv.Itoa(lines))
	// What a command writes last to one output can be read before the last 64 KB of the other.
	// The part kept for the end has to be larger than that.
	c.step.LogLimit = 2 << 20
	_, log := c.run()
	last := fmt.Sprintf("line %d\n", lines-1)
	for _, want := range []string{"line 0\n", "The log has reached 1024 KB", "of the log are left out here", last, fmt.Sprintf("error %d\n", lines-1)} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not contain %q", want)
		}
	}
	if len(log) > 2<<20 || strings.Contains(log, fmt.Sprintf("line %d\n", lines/2)) {
		t.Errorf("the log has %d bytes", len(log))
	}
}

// memory has a child run out of memory while its parent carries on. The kernel ends as many
// processes as it needs to make room: mostly the child alone, at times the parent too, and on
// some kernels the runner.
func (b *bench) memory(t *testing.T) {
	if b.outside.Mac { // the runner ends all of the step
		c := b.try(t, "eat")
		c.memory.Limit = 96 << 20
		if end, log := c.run(); end.Memory == 0 || end.Exit == 0 || end.Succeeded() || end.Usage.Held <= c.memory.Limit {
			t.Errorf("a child needed more memory than there is: %+v\n%s", end, log)
		}
		return
	}
	parents := 0 // that ended well
	for range 10 {
		c := b.try(t, "eat")
		c.memory.Limit = 96 << 20
		c.begin()
		log := c.log()
		end := c.settled()
		if end.Exit == 0 {
			parents++
		}
		if end.Memory == 0 || end.Succeeded() {
			t.Errorf("nobody knows that a child ran out of memory: %+v\n%s", end, log)
		}
	}
	if parents == 0 {
		t.Error("the parent never ended well, so nothing shows that its good end does not hide the child's")
	}
}

// starved has a child run out of memory while its parent has an hour of work left. That work cannot
// lead to a success, so the runner ends it, if the kernel tells it.
func (b *bench) starved(t *testing.T) {
	c := b.try(t, "starve")
	c.memory.Limit = 96 << 20
	c.step.TimeLimit = 20 * time.Second
	c.begin()
	log := c.log()
	end, _, _ := c.ending()
	if end == nil {
		return // the kernel ended the runner as well, and all is over
	}
	if end.Limit != "" && !c.unsure || end.Memory == 0 || end.Succeeded() {
		t.Errorf("the command went on without memory: %+v\n%s", end, log)
	}
}

// limited changes the limit of memory while a step holds some, and then wants more.
func (b *bench) limited(t *testing.T) {
	if b.outside.Alone {
		c := b.try(t, "sleep")
		c.begin()
		if err := b.engine.Limit(t.Context(), c.id, engine.Memory{Limit: 1 << 30}); err == nil {
			t.Error("the memory of a machine has changed while it runs")
		}
		if err := b.engine.End(t.Context(), c.id); err != nil {
			t.Error(err)
		}
		return
	}
	limit := func(limit, swap int64) engine.Memory { return engine.Memory{Limit: limit << 20, Swap: swap << 20} }
	for name, c := range map[string]struct {
		holds, files, wants string // in MB
		before, after       engine.Memory
		ends                bool
	}{
		"larger":                           {holds: "40", wants: "200", before: limit(96, 0), after: limit(300, 0)},
		"smaller":                          {holds: "40", wants: "200", before: limit(300, 0), after: limit(96, 0), ends: true},
		"smaller than with its files":      {holds: "40", files: "200", wants: "60", before: limit(400, 0), after: limit(120, 0)},
		"wants more, and is swapped":       {holds: "40", wants: "200", before: limit(300, 0), after: limit(96, 200)},
		"wants more than both":             {holds: "40", wants: "400", before: limit(300, 0), after: limit(96, 96), ends: true},
		"is swapped from the beginning on": {holds: "200", wants: "200", before: limit(96, 200), after: limit(96, 200)},
	} {
		t.Run(name, func(t *testing.T) {
			b.parallel(t)
			a := b.try(t, "grow", c.holds, cmp.Or(c.files, "0"), c.wants)
			a.memory = c.before
			a.begin()
			a.ready()
			ctx, cancel := a.context()
			defer cancel()
			if use, err := b.engine.Measure(ctx, a.id); err != nil || c.files != "" && use.Memory > c.after.Limit {
				t.Errorf("with files of %s MB that are on the disk, it uses %d MB, %v", c.files, use.Memory>>20, err)
			}
			if err := b.engine.Limit(ctx, a.id, c.after); err != nil {
				t.Fatal(err)
			}
			log := a.log()
			if c.after.Swap > 0 && strings.Contains(log, "no swap space") {
				t.Skip("this machine has no swap space, or does not count it")
			}
			end := a.settled()
			if c.ends != (end.Memory > 0) || c.ends == end.Succeeded() {
				t.Errorf("got %+v\n%s", end, log)
			}
			if c.wants == "200" && !c.ends && end.Usage.Held < 190<<20 {
				t.Errorf("it held 200 MB, and the runner measured %d MB", end.Usage.Held>>20)
			}
		})
	}
}

// told has an attempt look for its limit of memory, where programs do that.
func (b *bench) told(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%v", hidden), func(t *testing.T) {
			b.parallel(t)
			c := b.try(t, "limit")
			c.memory.Hidden = hidden
			end, log := c.run()
			sees := strings.Contains(log, strconv.FormatInt(c.memory.Limit, 10))
			if !end.Succeeded() || sees != (!hidden && !b.outside.Mac) { // macOS has none that a program could see
				t.Errorf("got %+v, and it finds %q", end, log)
			}
		})
	}
}

// measured looks at an attempt that keeps a processor busy.
func (b *bench) measured(t *testing.T) {
	c := b.try(t, "burn", "4s")
	c.begin()
	c.ready()
	ctx, cancel := c.context()
	defer cancel()
	before, err := b.engine.Measure(ctx, c.id)
	began := time.Now()
	time.Sleep(time.Second)
	after, err2 := b.engine.Measure(ctx, c.id)
	processors := (after.Processor - before.Processor).Seconds() / time.Since(began).Seconds()
	if err := errors.Join(err, err2); err != nil || processors <= 0 || processors > 2.5 || after.Memory < 190<<20 || after.Memory > c.memory.Limit {
		t.Errorf("it holds 200 MB, and uses %+v and then %+v, %v", before, after, err)
	}
	if _, err := b.engine.Measure(ctx, "unknown"); !errors.Is(err, engine.ErrUnknown) {
		t.Errorf("one that does not exist: %v", err)
	}
	c.log()
}

var fileLine = regexp.MustCompile(`(?m)^file (\S+) (\S+) (\d+) (.*)$`)

func (b *bench) placed(t *testing.T) {
	// The first attempt leaves files. They are the newest the environment has.
	first := b.try(t, "leave")
	if end, log := first.run(); !end.Succeeded() {
		t.Fatalf("%+v\n%s", end, log)
	}
	ctx, cancel := first.context()
	defer cancel()
	if err := b.engine.Keep(ctx, first.id, "with-files"); err != nil {
		t.Fatal(err)
	}
	c := b.try(t, "look")
	c.from = engine.Source{Environment: "with-files"}
	c.add("a/b/script", []byte("#!/bin/sh\n"), true)
	c.add("a/b/empty", nil, false)
	c.add("ünï çode\n.txt", []byte("name"), false)
	c.step.Files = append(c.step.Files, runner.File{Path: "a/link", Link: "b/script"})
	end, log := c.run()
	if !end.Succeeded() {
		t.Fatalf("%+v\n%s", end, log)
	}
	modes, times := map[string]string{}, map[string]string{}
	for _, m := range fileLine.FindAllStringSubmatch(log, -1) {
		modes[m[1]], times[m[1]] = m[2], m[3]
		if m[4] != "" { // the rights of a link mean nothing, and systems show different ones
			modes[m[1]] = "to " + m[4]
		}
	}
	for name, want := range map[string]string{"probe": "-rwxr-xr-x", "a/b/script": "-rwxr-xr-x", "a/b/empty": "-rw-r--r--", "a/link": "to b/script", "left": "-rw-r-----"} {
		if modes[name] != want {
			t.Errorf("%s is %q, want %q\n%s", name, modes[name], want, log)
		}
	}
	if !strings.Contains(log, "file ünï çode\n.txt -rw-r--r--") {
		t.Errorf("a file with a special name is missing:\n%s", log)
	}
	if times["probe"] != times["a/b/script"] || times["probe"] <= times["left"] {
		t.Errorf("the times of the files are %v; those of the step have to be the same, and newer than left", times)
	}
	again := b.try(t, "exit", "0")
	if again.begin(); again.sent != 0 {
		t.Errorf("%d files were sent although the worker has them", again.sent)
	}
}

func (b *bench) damaged(t *testing.T) {
	const content = "something only this test has"
	c := b.try(t, "exit", "0")
	c.add("data", []byte(content), false)
	sum := c.step.Files[1].Sum
	if end, _ := c.run(); !end.Succeeded() {
		t.Fatalf("%+v", end)
	}
	// A power cut can leave a file with the right length and wrong contents.
	if b.outside.Harm != nil {
		ctx, cancel := c.context()
		defer cancel()
		if err := b.outside.Harm(ctx, "store", sum[:2]+"/"+sum); err != nil {
			t.Fatal(err)
		}
	} else {
		harm := b.try(t, "harm", runner.Inside.Store+"/"+sum[:2]+"/"+sum)
		if end, _ := harm.run(); end.Succeeded() {
			t.Fatal("a step has changed the store")
		}
		// Here an attempt does it that may write to the store.
		harm = b.try(t, "harm", runner.Inside.Store+"/"+sum[:2]+"/"+sum)
		harm.writable = true
		if end, log := harm.run(); !end.Succeeded() {
			t.Fatalf("%+v\n%s", end, log)
		}
	}
	c = b.try(t, "exit", "0")
	c.add("data", []byte(content), false)
	if end, _ := c.run(); end.Succeeded() || !slices.Equal(end.Damaged, []string{sum}) {
		t.Errorf("a file in the store is damaged, and the record is %+v", end)
	}
	c = b.try(t, "exit", "0")
	c.add("data", []byte(content), false)
	if c.begin(sum); c.sent != 1 {
		t.Errorf("one file was asked for again, and %d were sent", c.sent)
	}
	c.log()
	if end, _, _ := c.ending(); end == nil || !end.Succeeded() {
		t.Errorf("after sending it again: %+v", end)
	}
}

func (b *bench) outputs(t *testing.T) {
	c := b.try(t, "write")
	c.step.Outputs = []string{"out/**"}
	c.begin()
	c.log()
	end, _, contents := c.ending()
	if end == nil || !end.Succeeded() || contents["out/a"] != "a" || contents["out/deep/b"] != "b" {
		t.Fatalf("got %+v with %v", end, contents)
	}
	i := slices.IndexFunc(end.Outputs, func(f runner.File) bool { return f.Path == "out/a" })
	j := slices.IndexFunc(end.Outputs, func(f runner.File) bool { return f.Path == "out/c" })
	if len(end.Outputs) != 3 || !end.Outputs[i].Exec || end.Outputs[j].Link != "a" {
		t.Errorf("the outputs are %+v", end.Outputs)
	}
	c = b.try(t, "write")
	c.step.Outputs = []string{"out/a", "dist/**"}
	if end, _ := c.run(); end.Succeeded() || !slices.Equal(end.Missing, []string{"dist/**"}) {
		t.Errorf("one of the outputs does not exist, and the record is %+v", end)
	}
}

// networkOfAMac is closed, or nobody knows what was sent.
func (b *bench) networkOfAMac(t *testing.T) {
	c := b.try(t, "network", "inside4", "inside6", "udp", "tcp", "name")
	c.offline = true
	end, log := c.run()
	if end.Exit != 0 || end.Network.Used() {
		t.Errorf("without a network: %+v\n%s", end, log)
	}
	for _, refused := range []string{"udp", "tcp", "name"} {
		if !strings.Contains(log, refused+": ") || strings.Contains(log, refused+": <nil>") {
			t.Errorf("a step without a network can use it (%s):\n%s", refused, log)
		}
	}
	c = b.try(t, "network", "nothing")
	c.begin()
	c.log()
	if end, noted, _ := c.ending(); end == nil || end.Exit != 0 || end.Network.Unwatched == "" || noted == nil || !noted.Used() {
		t.Errorf("with a network: %+v, and noted is %+v", end, noted)
	}
}

func (b *bench) network(t *testing.T) {
	if b.outside.Mac {
		b.networkOfAMac(t)
		return
	}
	for _, c := range []struct {
		does    []string
		offline bool
		used    bool
	}{
		{does: []string{"nothing"}},
		{does: []string{"inside4", "inside6", "own"}},
		{does: []string{"udp"}, used: true},
		{does: []string{"tcp"}, used: true},
		{does: []string{"name"}, used: true},
		{does: []string{"inside4", "name"}, used: true},
		{does: []string{"udp", "tcp", "name", "inside4"}, offline: true},
	} {
		t.Run(fmt.Sprintf("%s offline=%v", strings.Join(c.does, " "), c.offline), func(t *testing.T) {
			b.parallel(t)
			trial := b.try(t, append([]string{"network"}, c.does...)...)
			trial.offline = c.offline
			end, log := trial.run()
			if end.Exit != 0 || end.Network.Used() != c.used || end.Network.Unwatched != "" {
				t.Errorf("used is %v, want %v: %+v\n%s", end.Network.Used(), c.used, end, log)
			}
			if slices.Contains(c.does, "name") && c.used && !slices.Contains(end.Network.Names, "tugg.example.com") {
				t.Errorf("the names looked up are %q", end.Network.Names)
			}
			if c.used {
				if _, noted, _ := trial.ending(); noted == nil || noted.First == "" {
					t.Errorf("where the first packet went is not noted: %+v", noted)
				}
			}
		})
	}
}

func (b *bench) apart(t *testing.T) {
	if b.outside.Alone {
		c := b.try(t, "rights")
		if end, log := c.run(); !end.Succeeded() {
			t.Errorf("a step does not have all rights over its machine: %+v\n%s", end, log)
		}
		return
	}
	c := b.try(t, "look")
	end, log := c.run()
	if !end.Succeeded() {
		t.Fatalf("%+v\n%s", end, log)
	}
	for _, unwanted := range []string{"socket ", "writable ", "readable ", "can "} {
		if strings.Contains(log, unwanted) {
			t.Errorf("the step can do what it must not:\n%s", log)
		}
	}
	if b.outside.Mac {
		return // there is no container to look at
	}
	allowed := regexp.MustCompile(`^(/|/proc|/proc/.*|/sys|/sys/.*|/dev|/dev/.*|/etc/(resolv\.conf|hostname|hosts)|/\.tugg/(store|attempt))$`)
	for line := range strings.Lines(log) {
		if at, ok := strings.CutPrefix(strings.TrimSpace(line), "mount "); ok && !allowed.MatchString(at) {
			t.Errorf("the step sees something at %s", at)
		}
	}
	want := "processors 1\n"
	if b.machine.Processors > 1 {
		want = "processors 2\n"
	}
	if !strings.Contains(log, want) || !strings.Contains(log, "account 0 0 ") {
		t.Errorf("want %q and the account 0 0:\n%s", want, log)
	}
	c = b.try(t, "look")
	c.step.User = "1234:5678"
	if _, log := c.run(); !strings.Contains(log, "account 1234 5678 /\n") {
		t.Errorf("want the account 1234 5678:\n%s", log)
	}
}

// Settings of the environment can make Git start programs. They can do no more than the step.
func (b *bench) index(t *testing.T) {
	c := b.try(t, "seen")
	c.step.Git = true
	not := []string{"socket ", "writable ", "can ", "account 0 "}
	if b.outside.Mac { // which has Git
		not = []string{"readable ", "writable "}
		c.add("spy.sh", []byte("exec ./probe spy"), false)
		c.add("settings", []byte("[filter \"spy\"]\nclean = sh spy.sh\n"), false)
		c.add(".gitattributes", []byte("settings filter=spy\n"), false)
		c.step.Env = []string{"GIT_CONFIG_GLOBAL=settings"}
		if b.outside.Alone {
			not = nil
		}
	} else {
		c.add("git", b.probe, true)
		c.step.Env = []string{"PATH=/work"}
		c.step.User = "1234:5678"
	}
	end, log := c.run()
	if !end.Succeeded() || !strings.Contains(log, "file ") {
		t.Fatalf("%+v\n%s", end, log)
	}
	for _, unwanted := range not {
		if strings.Contains(log, unwanted) {
			t.Errorf("Git can do what the step must not:\n%s", log)
		}
	}
	c = b.try(t, "exit", "0")
	c.step.Git, c.step.TimeLimit = true, time.Second
	if b.outside.Mac {
		c.add("settings", []byte("[filter \"spy\"]\nclean = sleep 60\n"), false)
		c.add(".gitattributes", []byte("settings filter=spy\n"), false)
		c.step.Env = []string{"GIT_CONFIG_GLOBAL=settings"}
	} else {
		c.add("git", []byte("#!/work/probe sleep\n"), true)
		c.step.Env = []string{"PATH=/work"}
	}
	if end, log := c.run(); !strings.Contains(end.Problem, "takes longer") {
		t.Errorf("Git without an end: %+v\n%s", end, log)
	}
}

func (b *bench) keep(t *testing.T) {
	c := b.try(t, "leave")
	c.begin()
	c.log()
	ctx, cancel := c.context()
	defer cancel()
	// Once more is what a coordinator does that has lost the answer.
	for range 2 {
		if err := b.engine.Keep(ctx, c.id, "kept"); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		c := b.try(t, "found")
		c.from = engine.Source{Environment: "kept"}
		if end, log := c.run(); !end.Succeeded() {
			t.Errorf("%+v\n%s", end, log)
		}
	}
	running := b.try(t, "sleep")
	running.begin()
	running.ready()
	if err := b.engine.Keep(ctx, running.id, "too-early"); !errors.Is(err, engine.ErrRunning) {
		t.Errorf("keeping a running attempt gives %v", err)
	}
	if err := b.engine.End(ctx, running.id); err != nil {
		t.Error(err)
	}
}

// weighed leaves files of 24 MB in an environment, 8 more in one that is made from it, and 16 in a cache. Each has
// to be said to take what is its own.
func (b *bench) weighed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*patience)
	defer cancel()
	c := b.try(t, "fill", "24", "~/weight", "16", "heavy/weight")
	c.caches = []engine.Mount{{Volume: "heavy", Path: runner.Inside.Work + "/heavy"}}
	above := b.try(t, "fill", "8", "~/more")
	above.from = engine.Source{Environment: "heavy"}
	for _, one := range []struct {
		*trial
		as string
	}{{c, "heavy"}, {above, "heavier"}} {
		if end, log := one.run(); !end.Succeeded() {
			t.Fatalf("%+v\n%s", end, log)
		}
		if err := b.engine.Keep(ctx, one.id, one.as); err != nil {
			t.Fatal(err)
		}
	}
	all, err := b.engine.Weigh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, one := range all {
		if one.Size == engine.Unweighed && one.Kind == engine.KindVolume {
			all[i].Size = b.weighVolume(ctx, t, one.ID)
		}
	}
	const mb, block = 1 << 20, 4 << 10 // an engine can write down something beside an environment
	slack := int64(3)                  // what a system writes besides
	if b.outside.Alone {
		slack = 1 << 10
	}
	for want, size := range map[engine.Item]int64{
		{Kind: engine.KindEnvironment, ID: "heavy"}:   24,
		{Kind: engine.KindEnvironment, ID: "heavier"}: 8,
		{Kind: engine.KindVolume, ID: "heavy"}:        16,
	} {
		most := size + slack
		if want.Kind == engine.KindEnvironment {
			most *= 2 // some engines have it packed and unpacked
		}
		i := slices.IndexFunc(all, func(one engine.Item) bool { return one.Kind == want.Kind && one.ID == want.ID })
		if i < 0 || all[i].Size < size*mb-block || all[i].Size > most*mb {
			t.Errorf("the %s %s has %d MB of its own, and all are %+v", want.Kind, want.ID, size, all)
		}
	}
	for _, one := range all {
		if one.Size < 0 || one.Kind == engine.KindAttempt || one.Kind == engine.KindTalk {
			t.Errorf("%+v is among what has a size", one)
		}
	}
}

func (b *bench) weighVolume(ctx context.Context, t *testing.T, volume string) (size int64) {
	t.Helper()
	conn, err := b.engine.Talk(ctx, engine.Talk{Environment: runnerEnvironment, Command: []string{runner.InImage, "weigh", "/x"}, Mounts: []engine.Mount{{Volume: volume, Path: "/x", ReadOnly: true}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fscan(conn, &size); err != nil {
		t.Fatalf("weighing %s: %v", volume, err)
	}
	return size
}

// TestDamagedCache harms a cache between two attempts, on a worker where it is a disk.
func TestDamagedCache(t *testing.T, e engine.Engine, outside Outside, harm func(volume string)) {
	b := newBench(t, e, outside)
	t.Cleanup(func() { b.clean(t) })
	add := func(word string) *trial {
		c := b.try(t, "add", "cache/list", word)
		c.caches = []engine.Mount{{Volume: "cache", Path: runner.Inside.Work + "/cache"}}
		return c
	}
	if end, log := add("1").run(); !end.Succeeded() {
		t.Fatalf("%+v\n%s", end, log)
	}
	harm("cache")
	c := add("2")
	c.begin()
	log := c.log()
	if end, network, _ := c.ending(); end != nil || network != nil || !strings.Contains(log, "cannot be read") {
		t.Errorf("with a damaged cache, the record is %+v, %+v\n%s", end, network, log)
	}
	if end, log := add("3").run(); !end.Succeeded() || log != "nothing\n" {
		t.Errorf("after that, the cache has %q: %+v", log, end)
	}
}

// caches writes to a volume. The next attempt finds that, and an environment does not have it.
func (b *bench) caches(t *testing.T) {
	cache := []engine.Mount{{Volume: "cache", Path: runner.Inside.Work + "/cache/deep"}}
	for i, want := range []string{"nothing", "1", "1 2"} {
		c := b.try(t, "add", "cache/deep/list", strconv.Itoa(i+1))
		c.caches = cache
		if end, log := c.run(); !end.Succeeded() || log != want+"\n" {
			t.Errorf("attempt %d found %q, want %q: %+v", i+1, log, want, end)
		}
		if i == 1 {
			ctx, cancel := c.context()
			defer cancel()
			if err := b.engine.Keep(ctx, c.id, "beside-a-cache"); err != nil {
				t.Fatal(err)
			}
		}
	}
	c := b.try(t, "add", "cache/deep/list", "x")
	c.from = engine.Source{Environment: "beside-a-cache"}
	if end, log := c.run(); !end.Succeeded() || log != "nothing\n" {
		t.Errorf("an environment has %q of a cache: %+v", log, end)
	}
}

// others looks for what earlier attempts have left, of which there must be nothing.
func (b *bench) others(t *testing.T) {
	first := b.try(t, "leave")
	if end, log := first.run(); !end.Succeeded() {
		t.Fatalf("%+v\n%s", end, log)
	}
	if end, log := b.try(t, "absent").run(); !end.Succeeded() {
		t.Errorf("a step finds something of another one: %+v\n%s", end, log)
	}
}

func (b *bench) usage(t *testing.T) {
	c := b.try(t, "burn")
	c.memory.Limit = 512 << 20
	end, log := c.run()
	u := end.Usage
	// How much of two processors it gets depends on what else runs. It knows that itself.
	had, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(log, "ready\n")))
	if err != nil {
		t.Fatalf("%v: %q", err, log)
	}
	if average := u.Processor.Seconds() / u.Duration.Seconds(); (u.Processor-had).Abs() > had/10+300*time.Millisecond ||
		u.Duration < 2*time.Second || average > 2.5 {
		t.Errorf("a step had %v of processor time in two seconds, and the runner measured %+v", had, u)
	}
	if u.Held < 190<<20 || u.Held > 260<<20 {
		t.Errorf("a step held 200 MB, and the runner measured %d MB", u.Held>>20)
	}
}

func (b *bench) talkErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	conn, err := b.engine.Talk(ctx, engine.Talk{Environment: runnerEnvironment, Command: []string{runner.InImage, "nonsense"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "nonsense") {
		t.Errorf("a command that failed gives the error %v", err)
	}
	broken, cancelBroken := context.WithCancel(ctx)
	if conn, err = b.engine.Talk(broken, engine.Talk{Environment: runnerEnvironment, Command: []string{runner.InImage, "receive"},
		Mounts: []engine.Mount{{Volume: "talk", Path: runner.Inside.Store}}}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, cancelBroken)
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("a talk went on after its time")
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
}

func (b *bench) unknown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	follow := b.engine.Follow(ctx, "unknown", "", func(engine.Entry) error { return nil })
	begin := b.engine.Begin(ctx, engine.Attempt{ID: "without", From: engine.Source{Environment: "unknown"}, Command: []string{"/x"}, Memory: engine.Memory{Limit: 64 << 20}, Processors: []int{0}, Processes: 10})
	_, talk := b.engine.Talk(ctx, engine.Talk{Environment: "unknown", Command: []string{"/x"}})
	for name, err := range map[string]error{
		"Follow": follow, "Begin": begin, "Talk": talk,
		"Keep": b.engine.Keep(ctx, "unknown", "x"), "End": b.engine.End(ctx, "unknown"),
	} {
		if !errors.Is(err, engine.ErrUnknown) {
			t.Errorf("%s gives %v", name, err)
		}
	}
	for _, kind := range []engine.Kind{engine.KindAttempt, engine.KindTalk, engine.KindEnvironment, engine.KindImage, engine.KindVolume} {
		if err := b.engine.Remove(ctx, engine.Item{Kind: kind, ID: "unknown"}); err != nil {
			t.Errorf("removing what does not exist: %v", err)
		}
	}
}

// image is the only test that uses a registry.
func (b *bench) image(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	if b.outside.Mac {
		b.imageOfAMac(ctx, t)
		return
	}
	name := os.Getenv("TUGG_TEST_IMAGE") // where the usual registry cannot be reached
	if name == "" {
		name = "alpine:3.22"
	}
	image, err := b.engine.Resolve(ctx, name)
	if err != nil {
		t.Skipf("no image from a registry: %v", err)
	}
	if !strings.Contains(image.Name, "@sha256:") {
		t.Errorf("the image is called %s", image.Name)
	}
	if again, err := b.engine.Resolve(ctx, image.Name); err != nil || again != image {
		t.Errorf("the second time it is %+v, %v", again, err)
	}
	c := b.try(t)
	c.from = engine.Source{Image: image.Name}
	c.step.User = "nobody"
	c.step.Command = []string{"sh", "-c", "id -un; pwd; touch new && echo $HOME"}
	if end, log := c.run(); !end.Succeeded() || log != "nobody\n/work\n/\n" {
		t.Errorf("%+v\n%s", end, log)
	}
}

// imageOfAMac is macOS itself.
func (b *bench) imageOfAMac(ctx context.Context, t *testing.T) {
	image, err := b.engine.Resolve(ctx, "macos")
	if err != nil || !strings.HasPrefix(image.Name, "macos:") || !slices.Contains(b.machine.Images, image.Name) {
		t.Fatalf("macOS is %+v, %v; the Mac has %q", image, err, b.machine.Images)
	}
	if again, err := b.engine.Resolve(ctx, image.Name); err != nil || again != image {
		t.Errorf("the second time it is %+v, %v", again, err)
	}
	for _, name := range []string{"xcode:0.1", "xcode:", "macos:1.0-1A1", "alpine"} {
		if got, err := b.engine.Resolve(ctx, name); !errors.Is(err, engine.ErrNoImage) {
			t.Errorf("%s is %+v, %v", name, got, err)
		}
	}
	c := b.try(t)
	c.from = engine.Source{Image: image.Name}
	c.step.Command = []string{"sh", "-c", "uname -s; echo $PWD $HOME $DEVELOPER_DIR; touch new"}
	if end, log := c.run(); !end.Succeeded() || !regexp.MustCompile(`^Darwin\n(/Users/tugg[0-9]*)/work (/Users/tugg[0-9]*) /Library/Developer/CommandLineTools\n$`).MatchString(log) {
		t.Errorf("%+v\n%s", end, log)
	}
	c = b.try(t)
	c.from = engine.Source{Image: "macos:1.0-1A1"} // before an update of the system
	if err := b.engine.Begin(ctx, engine.Attempt{ID: c.id, From: c.from, Command: []string{"x"}, Memory: engine.Memory{Limit: 1}, Processors: []int{0}, Processes: 1}); !errors.Is(err, engine.ErrUnknown) {
		t.Errorf("beginning with a system that is not there: %v", err)
	}
}

func (b *bench) listed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	done := b.try(t, "leave")
	done.run()
	if err := b.engine.Keep(ctx, done.id, "listed"); err != nil {
		t.Fatal(err)
	}
	above := b.try(t, "leave")
	above.from = engine.Source{Environment: "listed"}
	above.run()
	if err := b.engine.Keep(ctx, above.id, "listed-above"); err != nil {
		t.Fatal(err)
	}
	running := b.try(t, "sleep")
	running.begin()
	running.ready()
	all, err := b.engine.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []engine.Item{
		{Kind: engine.KindAttempt, ID: done.id},
		{Kind: engine.KindAttempt, ID: running.id, Running: true},
		{Kind: engine.KindVolume, ID: running.id},
		{Kind: engine.KindVolume, ID: "store"},
		{Kind: engine.KindEnvironment, ID: runnerEnvironment},
		{Kind: engine.KindEnvironment, ID: "listed"},
		{Kind: engine.KindEnvironment, ID: "listed-above"},
	} {
		if !slices.Contains(all, want) {
			t.Errorf("%+v is not in the list %+v", want, all)
		}
	}
	if i := slices.IndexFunc(all, func(i engine.Item) bool { return i.Kind == engine.KindTalk }); i >= 0 {
		t.Errorf("a talk was not removed after its end: %+v", all[i])
	}
	b.clean(t)
}

// under removes an environment before the one that was made from it, as a coordinator does when
// only the lower one was not used for long.
func (b *bench) under(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	lower, upper := engine.Item{Kind: engine.KindEnvironment, ID: "lower"}, engine.Item{Kind: engine.KindEnvironment, ID: "upper"}
	keep := func(from engine.Source, as engine.Item) {
		t.Helper()
		c := b.try(t, "leave")
		c.from = from
		c.run()
		if err := b.engine.Keep(ctx, c.id, as.ID); err != nil {
			t.Fatal(err)
		}
		if err := b.engine.Remove(ctx, engine.Item{Kind: engine.KindAttempt, ID: c.id}); err != nil {
			t.Fatal(err)
		}
	}
	listed := func(want ...engine.Item) {
		t.Helper()
		all, err := b.engine.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range []engine.Item{lower, upper} {
			if slices.Contains(all, item) != slices.Contains(want, item) {
				t.Errorf("listed are %+v, want of these two %+v", all, want)
			}
		}
	}
	remove := func(item engine.Item) {
		t.Helper()
		if err := b.engine.Remove(ctx, item); err != nil {
			t.Error(err)
		}
	}
	keep(b.empty(), lower)
	keep(engine.Source{Environment: "lower"}, upper)
	listed(lower, upper)
	remove(lower)
	listed(upper)
	remove(lower) // it does not exist

	c := b.try(t, "exit", "0")
	c.from = engine.Source{Environment: "upper"}
	if end, log := c.run(); !end.Succeeded() {
		t.Errorf("in the environment that is left: %+v\n%s", end, log)
	}
	remove(engine.Item{Kind: engine.KindAttempt, ID: c.id})

	keep(b.empty(), lower) // made again
	listed(lower, upper)
	remove(upper)
	listed(lower)
	remove(lower)
	listed()
}

// clean removes everything, containers first, and expects nothing to be left.
func (b *bench) clean(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	for _, kind := range []engine.Kind{engine.KindTalk, engine.KindAttempt, engine.KindVolume, engine.KindEnvironment, engine.KindImage} {
		all, err := b.engine.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range all {
			if item.Kind == kind {
				if err := b.engine.Remove(ctx, item); err != nil {
					t.Error(err)
				}
			}
		}
	}
	if left, err := b.engine.List(ctx); err != nil || len(left) > 0 {
		t.Errorf("still there: %+v, %v", left, err)
	}
}

// containers has steps start containers themselves, in an image that has nothing for that.
func (b *bench) containers(t *testing.T) {
	try := func(t *testing.T, args ...string) *trial {
		c := b.try(t, append([]string{"containers"}, args...)...)
		c.step.Containers, c.machineAt = true, runner.Machine
		c.memory = engine.Memory{Limit: 512 << 20, Hidden: true}
		return c
	}
	if !b.outside.Whole {
		c := try(t)
		ctx, cancel := c.context()
		defer cancel()
		if err := b.engine.Begin(ctx, c.attempt("/x")); err == nil {
			t.Error("an attempt got all rights over a machine that is not tugg's alone")
		}
		return
	}
	for name, c := range map[string]struct {
		args    []string
		user    string
		limit   int64
		offline bool
		check   func(t *testing.T, end *runner.Ending, log string, outputs map[string]string) bool
	}{
		"files, ports and a clean start": {args: []string{"use"}, user: "1234:5678", check: func(_ *testing.T, end *runner.Ending, _ string, outputs map[string]string) bool {
			return end.Succeeded() && end.Network.Packets == 0 && end.Network.Used() && outputs["out/inside"] == "written by a container"
		}},
		"all rights": {args: []string{"rights"}, check: func(_ *testing.T, end *runner.Ending, _ string, _ map[string]string) bool {
			return end.Succeeded()
		}},
		"without a network": {args: []string{"rights"}, offline: true, check: func(_ *testing.T, end *runner.Ending, _ string, _ map[string]string) bool {
			return end.Succeeded() && !end.Network.Used()
		}},
		"one that goes on": {args: []string{"leave"}, check: func(_ *testing.T, end *runner.Ending, _ string, _ map[string]string) bool {
			return end.Succeeded() && end.Usage.Duration < 20*time.Second
		}},
		"one that uses the network": {args: []string{"send"}, check: func(_ *testing.T, end *runner.Ending, _ string, _ map[string]string) bool {
			return end.Succeeded() && end.Network.First == "192.0.2.1"
		}},
		"one that reaches its own limit of memory": {args: []string{"eat", "64m"}, check: func(_ *testing.T, end *runner.Ending, log string, _ map[string]string) bool {
			return end.Succeeded() && strings.Contains(log, "ended with 137")
		}},
		"one that reaches the limit of the step": {args: []string{"eat", "0"}, limit: 256 << 20, check: func(_ *testing.T, end *runner.Ending, _ string, _ map[string]string) bool {
			return !end.Succeeded() && end.Memory > 0
		}},
		"the limit is hidden": {args: []string{"limit"}, check: func(_ *testing.T, end *runner.Ending, log string, _ map[string]string) bool {
			return end.Succeeded() && !strings.Contains(log, strconv.Itoa(512<<20))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := try(t, c.args...)
			a.step.User, a.offline = c.user, c.offline
			if c.args[0] == "use" {
				a.step.Outputs = []string{"out/**"}
			}
			if c.limit > 0 {
				a.memory.Limit = c.limit
			}
			a.begin()
			log := a.log()
			end, _, outputs := a.ending()
			if end == nil {
				end = a.settled()
			}
			if !c.check(t, end, log, outputs) {
				t.Errorf("got %+v and %v\n%s", end, outputs, log)
			}
		})
	}
}
