package coordinator

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

const gigabyte = 1 << 30

var prepared = engine.Item{Kind: engine.KindImage, ID: "system"}

// addMacs has a machine start others with macOS, which was prepared there.
func (h house) addMacs(t *testing.T, name string, processors int, gigabytes int64) *machine {
	m := h.add(t, macsOf(name), processors, gigabytes)
	m.is.Images = []string{withoutXcode + ",machine", withoutXcode + ",machine,sip"}
	m.is.Note = "a word for its owner"
	m.items = []engine.Item{prepared}
	return m
}

// A Mac gives steps machines with macOS, two at once, beside its containers. All of them share its memory.
func TestAMacWithMacs(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	mac, macs := h.add(t, "mac", 8, 16), h.addMacs(t, "mac", 8, 16)
	c := h.open(t, dir)
	defer func() { c.Close() }()
	w := added(t, c, api.NewWorker{Name: "mac", Address: "mac", Macs: true})
	if w.NoContainers || len(w.Accounts) > 0 || !slices.Equal(w.Macs, macs.is.Images) || w.Note != macs.is.Note || w.Memory != 12*gigabyte || !slices.Contains(macs.items, prepared) {
		t.Errorf("it was added as %+v, and has %v", w, macs.items)
	}
	limits := func() (all []int64) {
		macs.set(func() {
			for id, one := range macs.limits {
				if macs.reports[id].Ending == nil {
					all = append(all, one.Limit>>30)
				}
			}
		})
		slices.Sort(all)
		return all
	}

	// The first has 8 GB with its macOS. The second has what is left, and the third waits, whatever is free.
	one := submitFor(t, c, "1", engine.MacOSMachine, "macos")
	eventually(t, "the first runs", func() bool { return macs.runs() == 1 })
	two := submitFor(t, c, "2", engine.MacOSMachine, "macos,sip")
	eventually(t, "the second runs", func() bool { return macs.runs() == 2 })
	if got := limits(); !slices.Equal(got, []int64{3, 7}) {
		t.Errorf("they have %v GB", got)
	}
	three := submitFor(t, c, "3", engine.MacOSMachine, "macos")
	eventually(t, "the third waits", func() bool { return waitsFor(c, three) == "Waiting for other steps on mac." })
	all := c.Workers(t.Context(), true)
	if len(all) != 1 || len(all[0].Steps) != 2 || all[0].Steps[0].Memory != 8*gigabyte || all[0].Steps[1].Memory != 4*gigabyte {
		t.Errorf("the workers are described as %+v", all)
	}

	// The next coordinator knows all of that.
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.open(t, dir)
	eventually(t, "the steps are known again", func() bool { return len(c.Workers(t.Context(), false)[0].Steps) == 2 })
	eventually(t, "the third waits again", func() bool { return waitsFor(c, three) == "Waiting for other steps on mac." })
	if macs.runs() != 2 {
		t.Errorf("after a restart, %d run", macs.runs())
	}
	for _, id := range []int64{one, two, three} {
		eventually(t, "it ends", func() bool {
			macs.end()
			task, err := c.ledger.Task(id)
			return err == nil && task.State.Ended()
		})
		if end, said := outcome(t, c, id); end.State != api.Succeeded || end.Worker != "mac" {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}

	// A step waits as long as the machines of other programs keep it from starting, and says so.
	macs.set(func() { macs.full = 2 })
	four := submitFor(t, c, "4", engine.MacOSMachine, "macos")
	eventually(t, "it says for what it waits", func() bool { return strings.Contains(waitsFor(c, four), engine.ErrFull.Error()) })
	eventually(t, "it runs", func() bool { return macs.runs() == 1 && waitsFor(c, four) == "" })
	if got := limits(); !slices.Equal(got, []int64{3}) { // it held 1 GB before
		t.Errorf("the next time, it has %v GB", got)
	}
	macs.end()
	if end, said := outcome(t, c, four); end.State != api.Succeeded || strings.Contains(said, "interrupted") {
		t.Errorf("it ended as %+v: %s", end, said)
	}

	// The sandbox is something else.
	if end, _ := outcome(t, c, submitFor(t, c, "5", engine.MacOS, "macos")); end.State != api.Unable || !strings.Contains(end.Reason, "--macos") {
		t.Errorf("without an account, it ended as %+v", end)
	}

	// The worker keeps them when it is added again, and they go with it.
	if w := added(t, c, api.NewWorker{Name: "mac", Address: "mac"}); len(w.Macs) != 2 || !slices.Contains(macs.items, prepared) {
		t.Errorf("added again, it is %+v", w)
	}
	if err := c.RemoveWorker(t.Context(), "mac", false); err != nil || len(c.list()) != 0 || slices.Contains(macs.items, prepared) {
		t.Errorf("it was removed with %v, and there are %d", err, len(c.list()))
	}
	added(t, c, api.NewWorker{Name: "mac", Address: "mac"})
	if end, _ := outcome(t, c, submitFor(t, c, "6", engine.MacOSMachine, "macos")); end.State != api.Unable || !strings.Contains(end.Reason, "--macos-machine") {
		t.Errorf("without machines, it ended as %+v", end)
	}
	if mac.runs() != 0 {
		t.Error("something ran in a container")
	}
}

// A Mac can have nothing but these machines. One that lacks what they need is not added.
func TestAMacWithNothingElse(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	h.add(t, "mac", 8, 16).bare = true
	macs := h.addMacs(t, "mac", 8, 16)
	c := h.open(t, dir)
	defer c.Close()
	asked := api.NewWorker{Name: "mac", Address: "mac", Macs: true}

	images := macs.is.Images
	macs.is.Images = nil
	if _, err := c.AddWorker(t.Context(), asked); err == nil || !strings.Contains(err.Error(), "--macos-machine") {
		t.Errorf("without a prepared macOS, it was added: %v", err)
	}
	macs.is.Images = images
	say(t, dir, "[worker.mac]\nmemory = \"3GB\"")
	if _, err := c.AddWorker(t.Context(), asked); err == nil || !strings.Contains(err.Error(), "at least 4 GB") {
		t.Errorf("with too little memory, it was added: %v", err)
	}
	say(t, dir, "[worker.mac]\nmemory = \"6GB\"")
	if w := added(t, c, asked); !w.NoContainers || len(w.Macs) != 2 || len(c.list()) != 1 || w.Memory != 6*gigabyte || !slices.Contains(macs.items, prepared) {
		t.Errorf("it was added as %+v", w)
	}
	id := submitFor(t, c, "1", engine.MacOSMachine, "macos")
	eventually(t, "it runs", func() bool { return macs.runs() == 1 })
	macs.end()
	if end, said := outcome(t, c, id); end.State != api.Succeeded {
		t.Errorf("it ended as %+v: %s", end, said)
	}
}

// Nothing is fetched for a machine with macOS, but an Xcode has to start there once, which takes long or fails.
func TestAnXcodeForMachines(t *testing.T) {
	t.Parallel()
	h := house{}
	h.add(t, "mac", 8, 16).bare = true
	macs := h.addMacs(t, "mac", 8, 16)
	macs.is.Images = []string{"macos:27.3-26C1,xcode:27.2-27B5,machine,sip"}
	macs.slow = tellAfter + 200*time.Millisecond
	c := h.open(t, t.TempDir())
	c.pause = 10 * time.Millisecond
	defer func() { c.Close() }()
	added(t, c, api.NewWorker{Name: "mac", Address: "mac", Macs: true})
	id := submitFor(t, c, "1", engine.MacOSMachine, "xcode:27.2,sip")
	eventually(t, "it runs", func() bool { return macs.runs() == 1 })
	macs.end()
	if end, said := outcome(t, c, id); end.State != api.Succeeded || !strings.Contains(said, "Starting Xcode 27.2 for the first time in a machine with macOS.") || strings.Contains(said, "Fetching") {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	macs.set(func() { macs.slow, macs.offline = 0, true })
	end, said := outcome(t, c, submitFor(t, c, "2", engine.MacOSMachine, "xcode:27.2,sip"))
	if end.State != api.Unable || !strings.Contains(end.Reason, "Xcode 27.2 cannot be used on mac: 403") || !strings.Contains(said, "Trying again") || strings.Contains(end.Reason+said, "registry") {
		t.Errorf("without it, it ended as %+v: %s", end, said)
	}
	for image, want := range map[string]string{"macos": "macOS", "macos:27.3-26C1,tools:1.2,machine": "macOS", "xcode:27.2": "Xcode 27.2", "xcode,sip": "Xcode", macs.is.Images[0]: "Xcode 27.2"} {
		if got := called(image); got != want {
			t.Errorf("%s is called %q", image, got)
		}
	}
}

func TestWhatAMachineWithMacOSNeeds(t *testing.T) {
	c := house{}.open(t, t.TempDir())
	defer c.Close()
	held := func(gigabytes float64) []ledger.Attempt {
		return []ledger.Attempt{{Ending: &runner.Ending{Usage: runner.Usage{Held: int64(gigabytes * gigabyte)}}}}
	}
	for name, one := range map[string]struct {
		runs      []ledger.Attempt
		declared  int64
		gives     int64 // the worker, in GB
		available int64
		memory    int64 // of the step, in GB
		more      int64
		own       int64 // of its macOS
	}{
		"never ran":                       {nil, 0, 16, 16, 3, 4, 1},
		"never ran, and less is there":    {nil, 0, 6, 16, 3, 2, 1},
		"never ran, and less is free":     {nil, 0, 16, 5, 3, 1, 1},
		"never ran, and nothing is free":  {nil, 0, 16, 1, 3, 0, 1},
		"needed little":                   {held(0.5), 0, 16, 16, 3, 0, 1},
		"needed a lot":                    {held(5), 0, 16, 16, 6, 0, 1},
		"needed more than there is":       {held(20), 0, 16, 16, 15, 0, 1},
		"declared":                        {held(5), 2, 16, 16, 2, 0, 2},
		"declared more than macOS leaves": {nil, 9, 16, 16, 9, 0, 1},
	} {
		w := newWorker(c, ledger.Worker{Name: "mac", System: engine.MacOSMachine, UsualProcessors: 8, UsualMemory: one.gives * gigabyte})
		w.load, w.looked = load.Load{Processors: 8, Idle: 8, Available: one.available * gigabyte}, time.Now()
		n := w.needOf(one.runs, api.Settings{Memory: one.declared * gigabyte})
		if !n.fixed || n.memory/gigabyte != one.memory || n.more != one.more*gigabyte || w.own(n.memory) != one.own*gigabyte {
			t.Errorf("%s: it needs %+v, and its macOS %s", name, n, megabytes(w.own(n.memory)))
		}
		if got := w.room.all(); got != one.gives*gigabyte {
			t.Errorf("%s: the worker gives %s", name, megabytes(got))
		}
	}
}

// Two steps at once are in machines. The next one has to wait for the one that ends first.
func TestTheTurnOfAStep(t *testing.T) {
	c := house{}.open(t, t.TempDir())
	defer c.Close()
	w := newWorker(c, ledger.Worker{Name: "mac", System: engine.MacOSMachine, UsualProcessors: 8, UsualMemory: 64 * gigabyte})
	a, b := &task{}, &task{}
	claims := func(all ...*claim) []*claim {
		for _, one := range all {
			one.wants = w
		}
		return all
	}
	for name, one := range map[string]struct {
		ahead, coming []*claim
		want          time.Duration
		on            int
	}{
		"nobody":                    {nil, nil, 0, 0},
		"one":                       {nil, claims(&claim{task: a, takes: time.Hour}), 0, 1},
		"one that follows itself":   {nil, claims(&claim{task: a, takes: time.Hour}, &claim{task: a, takes: time.Hour}), 0, 1},
		"two":                       {nil, claims(&claim{task: a, takes: time.Hour}, &claim{task: b, takes: time.Minute}), time.Minute, 2},
		"two, and one before it":    {claims(&claim{takes: 3 * time.Minute}), claims(&claim{task: a, takes: time.Hour}, &claim{task: b, takes: time.Minute}), 4 * time.Minute, 2},
		"one that is before it too": {claims(&claim{takes: 3 * time.Minute}), claims(&claim{task: a, takes: time.Hour}), 3 * time.Minute, 1},
	} {
		w.room.coming = one.coming
		if got := w.room.turn(w, one.ahead); got != one.want || w.room.on(w) != one.on {
			t.Errorf("%s: it waits %v, and %d are there", name, got, w.room.on(w))
		}
	}
}
