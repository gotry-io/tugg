package coordinator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

const (
	withoutXcode = "macos:27.3-26D1,tools:27.2"
	withXcode    = "macos:27.3-26D1,xcode:27.2-27B52"
)

func (h house) addAccount(t *testing.T, address string) *machine {
	m := h.add(t, address, 8, 16)
	m.is.Images = []string{withoutXcode, withXcode}
	return m
}

func submitFor(t *testing.T, c *Coordinator, key, system, image string) int64 {
	t.Helper()
	r := ask(key)
	r.Environment.System, r.Environment.Image = system, image
	task, err := c.Submit(r)
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// A Mac runs containers, and steps on itself under accounts, each of which has one step at a time.
func TestAMacWithAccounts(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	mac, first, second := h.add(t, "mac", 8, 16), h.addAccount(t, "tugg@mac"), h.addAccount(t, "tugg2@mac")
	c := h.open(t, dir)
	defer func() { c.Close() }()
	say(t, dir, "[worker.mac]\nmemory = \"3.5GB\"\nlabels = [\"home\"]")
	asked := api.NewWorker{Name: "mac", Address: "mac", Accounts: []string{"tugg@mac", "tugg2@mac"}}
	w := added(t, c, asked)
	if w.Name != "mac" || w.Address != "mac" || w.NoContainers || !slices.Equal(w.Accounts, asked.Accounts) || !slices.Equal(w.Images, first.is.Images) || w.Memory != 7<<29 {
		t.Errorf("it was added as %+v", w)
	}
	accounts := func() int { return first.runs() + second.runs() }

	// Each account runs one, and the third waits, although there is room for it.
	one := submitFor(t, c, "1", engine.MacOS, "macos")
	eventually(t, "the first runs", func() bool { return accounts() == 1 })
	two := submitFor(t, c, "2", engine.MacOS, "xcode:27.2")
	eventually(t, "the second runs on the other account", func() bool { return first.runs() == 1 && second.runs() == 1 })
	three := submitFor(t, c, "3", engine.MacOS, withXcode)
	eventually(t, "the third waits", func() bool {
		task, err := c.ledger.Task(three)
		return err == nil && task.Waits == "Waiting for other steps on mac."
	})
	// A container shares the memory with them.
	four := submitFor(t, c, "4", "", "x")
	eventually(t, "a container runs beside them", func() bool { return mac.runs() == 1 })
	five := submitFor(t, c, "5", "", "x")
	eventually(t, "there is no memory for another one", func() bool {
		task, err := c.ledger.Task(five)
		return err == nil && task.Waits == "Waiting for other steps on mac."
	})
	all := c.Workers(t.Context(), true)
	if len(all) != 1 || len(all[0].Steps) != 3 || all[0].Steps[0].Now == nil {
		t.Errorf("the workers are described as %+v", all)
	}
	if err := c.RemoveWorker(t.Context(), "mac", false); err == nil || !strings.Contains(err.Error(), "mac runs a step") {
		t.Errorf("it was removed while it ran steps: %v", err)
	}

	// The next coordinator knows all of that.
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = h.open(t, dir)
	eventually(t, "the steps are known again", func() bool { return len(c.Workers(t.Context(), false)[0].Steps) == 3 })
	if accounts() != 2 || mac.runs() != 1 {
		t.Errorf("after a restart, %d run on the accounts, and %d containers", accounts(), mac.runs())
	}
	eventually(t, "both that wait have looked at the machine", func() bool {
		c.waiting.mu.Lock()
		defer c.waiting.mu.Unlock()
		return len(c.waiting.claims) == 2 && !slices.ContainsFunc(c.waiting.claims, func(one *claim) bool { return one.wants == nil })
	})
	second.end()
	eventually(t, "the third runs", func() bool { return second.runs() == 1 })
	if first.runs() != 1 {
		t.Error("the third did not run where there was room")
	}
	for _, id := range []int64{two, three, one, four, five} {
		eventually(t, "it ends", func() bool {
			first.end()
			second.end()
			mac.end()
			task, err := c.ledger.Task(id)
			return err == nil && task.State.Ended()
		})
		if end, said := outcome(t, c, id); end.State != api.Succeeded || end.Worker != "mac" {
			t.Errorf("task %d ended as %+v: %s", id, end, said)
		}
	}

	// An Xcode that it does not have is said once, not for each account.
	if end, _ := outcome(t, c, submitFor(t, c, "6", engine.MacOS, "xcode:26.0")); end.State != api.Unable || strings.Count(end.Reason, "mac: ") != 1 {
		t.Errorf("without the Xcode, it ended as %+v", end)
	}
	// One that its owner has put there meanwhile is found.
	for _, m := range []*machine{first, second} {
		m.set(func() { m.is.Images = append(slices.Clone(m.is.Images), "macos:27.3-26D1,xcode:26.0-26A1") })
	}
	for _, m := range c.list() {
		m.mu.Lock()
		if m.link != nil {
			m.link.Close()
			m.link = nil
		}
		m.mu.Unlock()
	}
	seven := submitFor(t, c, "7", engine.MacOS, "xcode:26.0")
	eventually(t, "it runs with the new Xcode", func() bool { return accounts() == 1 })
	first.end()
	second.end()
	if end, said := outcome(t, c, seven); end.State != api.Succeeded {
		t.Errorf("with the new Xcode, it ended as %+v: %s", end, said)
	}

	// An account that is not given any more is left clean.
	left := engine.Item{Kind: engine.KindVolume, ID: "cache"}
	second.set(func() { second.items = []engine.Item{left} })
	asked.Accounts = asked.Accounts[:1]
	if w := added(t, c, asked); len(w.Accounts) != 1 || len(c.list()) != 2 || !slices.Contains(second.removed, left) {
		t.Errorf("with an account less, it is %+v, and there are %d", w, len(c.list()))
	}
	first.set(func() { first.items = []engine.Item{left} })
	if err := c.RemoveWorker(t.Context(), "mac", false); err != nil || len(c.list()) != 0 || !slices.Contains(first.removed, left) {
		t.Errorf("it was removed with %v, and there are %d", err, len(c.list()))
	}
}

// A Mac that is added again keeps its accounts. What its owner says holds for all of it, and without a word
// about that, it is the usual part of the whole Mac.
func TestAMacIsAddedAgain(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	h := house{}
	h.add(t, "mac", 8, 8) // its Docker has a part
	for _, one := range []string{"tugg@mac", "tugg2@mac"} {
		h.addAccount(t, one)
	}
	dir := t.TempDir()
	c := h.open(t, dir)
	defer c.Close()
	both := []string{"tugg@mac", "tugg2@mac"}
	for _, step := range []struct {
		accounts   []string
		says       string
		memory     int64
		containers int64 // of which they can have so much
		has        []string
	}{
		{nil, "", 6 * gb, 6 * gb, nil},
		{both, "", 12 * gb, 6 * gb, both},
		{nil, "", 12 * gb, 6 * gb, both},
		{nil, "10GB", 10 * gb, 6 * gb, both},
		{both[:1], "5GB", 5 * gb, 5 * gb, both[:1]},
	} {
		if step.says != "" {
			say(t, dir, "[worker.mac]\nmemory = \""+step.says+"\"")
		}
		w := added(t, c, api.NewWorker{Name: "mac", Address: "mac", Accounts: step.accounts})
		if w.Memory != step.memory || c.worker("mac").memory() != step.containers || !slices.Equal(w.Accounts, step.has) || w.NoContainers {
			t.Errorf("with %+v, it is %+v, and containers have %s", step, w, megabytes(c.worker("mac").memory()))
		}
	}
}

// Steps on a Mac and its containers take their memory from one room, in the order in which they came.
// One that waits for an account keeps no container waiting.
func TestTheRoomOfAMac(t *testing.T) {
	c := house{}.open(t, t.TempDir())
	defer c.Close()
	const gb = 1 << 30
	idle := load.Load{Processors: 8, Idle: 8, Available: 16 * gb}
	for name, one := range map[string]struct {
		busy   int    // accounts that have a step
		before string // systems of those that wait already, in their order: c for a container, m for macOS
		mine   string
		want   bool // it runs now
	}{
		"nobody before it":                     {0, "", "c", true},
		"one that takes the account":           {1, "m", "c", false},
		"one that waits for an account":        {2, "m", "c", true},
		"two, one of which gets an account":    {1, "mm", "c", false},
		"on macOS, nobody before it":           {1, "", "m", true},
		"on macOS, one that takes the account": {1, "m", "m", false},
		"on macOS, a container before it":      {1, "c", "m", false},
		"on macOS, without a free account":     {2, "", "m", false},
	} {
		mac := newWorker(c, ledger.Worker{Name: "mac", UsualProcessors: 8, UsualMemory: 16 * gb})
		accounts := []*worker{newWorker(c, ledger.Worker{Name: "mac/tugg", Beside: "mac", System: engine.MacOS, UsualProcessors: 8, UsualMemory: 16 * gb}), newWorker(c, ledger.Worker{Name: "mac/tugg2", Beside: "mac", System: engine.MacOS, UsualProcessors: 8, UsualMemory: 16 * gb})}
		for i, w := range accounts {
			w.share(mac)
			give([]*worker{mac, accounts[0], accounts[1]}, ledger.Said{})
			if i < one.busy {
				w.room.occupy(&claim{wants: w}, need{memory: gb}, time.Hour, gb, false)
			}
		}
		rest := int64(16-3-one.busy) * gb // so there is room for one step of 2 GB
		mac.room.occupy(&claim{wants: mac}, need{memory: rest}, time.Hour, rest, false)
		c.waiting.claims = nil
		run := func(system byte) (*worker, string) {
			options := []option{{w: mac}}
			if system == 'm' {
				options = []option{{w: accounts[0]}, {w: accounts[1]}}
			}
			for i := range options {
				options[i].w.load, options[i].w.looked = idle, time.Now()
				options[i].need, options[i].effort = need{memory: 2 * gb, processors: 1}, effort{work: 60, processors: 1}
			}
			mine := &claim{}
			c.waiting.claims = append(c.waiting.claims, mine)
			return c.pick(mine, options, 0)
		}
		for i := range one.before {
			// They are about to choose, and it is not their turn to do so.
			w := mac
			if one.before[i] == 'm' {
				w = accounts[0]
			}
			c.waiting.claims = append(c.waiting.claims, &claim{need: need{memory: 2 * gb, processors: 1}, takes: time.Minute, wants: w})
		}
		if w, why := run(one.mine[0]); (w != nil) != one.want {
			t.Errorf("%s: it got %v, %q", name, w != nil, why)
		}
	}
}

// A Mac needs no Docker for steps on itself.
func TestAMacWithoutDocker(t *testing.T) {
	t.Parallel()
	h, dir := house{}, t.TempDir()
	mac, account := h.add(t, "mac", 8, 16), h.addAccount(t, "tugg@mac")
	mac.bare = true
	c := h.open(t, dir)
	defer func() { c.Close() }()
	asked := api.NewWorker{Name: "mac", Address: "mac"}
	if _, err := c.AddWorker(t.Context(), asked); err == nil || !strings.Contains(err.Error(), "no Docker") {
		t.Errorf("one that runs nothing was added: %v", err)
	}
	asked.Accounts = []string{"tugg@mac"}
	if w := added(t, c, asked); w.Address != "mac" || !w.NoContainers || len(w.Accounts) != 1 {
		t.Errorf("it was added as %+v", w)
	}
	if end, _ := outcome(t, c, submitFor(t, c, "1", "", "x")); end.State != api.Unable || !strings.Contains(end.Reason, "no worker runs containers") {
		t.Errorf("a container ended as %+v", end)
	}
	// With Docker, it becomes the worker that has this account beside it.
	mac.bare = false
	if w := added(t, c, asked); w.NoContainers || len(w.Accounts) != 1 || len(c.list()) != 2 {
		t.Errorf("with Docker, it is %+v", w)
	}
	id := submitFor(t, c, "2", engine.MacOS, "macos")
	eventually(t, "it runs", func() bool { return account.runs() == 1 })
	account.end()
	if end, said := outcome(t, c, id); end.State != api.Succeeded {
		t.Errorf("it ended as %+v: %s", end, said)
	}
	if err := c.RemoveWorker(t.Context(), "mac/tugg", false); err == nil {
		t.Error("an account was removed as if it were a worker")
	}
	if err := c.RemoveWorker(t.Context(), "mac", false); err != nil {
		t.Error(err)
	}
	asked.Accounts = nil
	added(t, c, asked)
	if end, _ := outcome(t, c, submitFor(t, c, "3", engine.MacOS, "macos")); end.State != api.Unable || !strings.Contains(end.Reason, "--macos") {
		t.Errorf("without an account, it ended as %+v", end)
	}
}

// An account and a virtual machine have one step at a time. A step that has to begin again keeps its place,
// also while its environment is made once more. Otherwise another one would run beside it, and a virtual
// machine end with the first of the two.
func TestAStepThatBeginsAgainKeepsItsPlace(t *testing.T) {
	t.Parallel()
	// loses has a machine lose the environment of the first step, and get it again only when again is called.
	loses := func(m *machine) (again func()) {
		closed := make(chan struct{})
		m.set(func() { m.taken, m.again = 1, closed })
		return sync.OnceFunc(func() { close(closed) })
	}
	lost := func(m *machine) func() bool {
		return func() (is bool) { m.set(func() { is = m.missed }); return is }
	}
	succeeds := func(t *testing.T, c *Coordinator, m *machine, id int64) {
		t.Helper()
		eventually(t, "it runs", func() bool { return m.runs() == 1 })
		m.end()
		if end, said := outcome(t, c, id); end.State != api.Succeeded {
			t.Errorf("it ended as %+v: %s", end, said)
		}
	}

	t.Run("under an account", func(t *testing.T) {
		t.Parallel()
		h := house{}
		h.add(t, "mac", 8, 16)
		account := h.addAccount(t, "tugg@mac")
		again := loses(account)
		c := h.open(t, t.TempDir())
		defer c.Close()
		defer again()
		added(t, c, api.NewWorker{Name: "mac", Address: "mac", Accounts: []string{"tugg@mac"}})
		one := submitFor(t, c, "1", engine.MacOS, "macos")
		eventually(t, "the environment has disappeared", lost(account))
		two := submitFor(t, c, "2", engine.MacOS, "macos")
		eventually(t, "the second waits", func() bool {
			if waitsFor(c, two) == "Preparing on mac." {
				t.Fatal("it has the account of the first")
			}
			return waitsFor(c, two) == "Waiting for other steps on mac."
		})
		again()
		succeeds(t, c, account, one)
		succeeds(t, c, account, two)
	})

	t.Run("in a virtual machine", func(t *testing.T) {
		t.Parallel()
		h := house{}
		_, mac := h.addMac(t, "mac", 8, 16)
		first, second := mac.at(1), mac.at(2)
		again := loses(first)
		c := h.open(t, t.TempDir())
		defer c.Close()
		defer again()
		added(t, c, api.NewWorker{Name: "mac", Address: "mac"})
		one := submitWith(t, c, "1", api.Settings{})
		eventually(t, "the environment has disappeared", lost(first))
		two := submitWith(t, c, "2", api.Settings{})
		eventually(t, "the second runs", func() bool {
			if other := c.worker("mac#02"); waitsFor(c, two) == "Preparing on mac." && !other.room.chosen(other) {
				t.Fatal("it has the machine of the first")
			}
			return second.runs() == 1
		})
		again()
		succeeds(t, c, first, one)
		succeeds(t, c, second, two)
	})
}

// Making an environment may start the same programs without the sandbox as the command itself: SwiftPM needs that
// for fetching packages too.
func TestInstallingOutsideTheSandbox(t *testing.T) {
	t.Parallel()
	h := house{}
	_, mac := h.add(t, "mac", 8, 16), h.addAccount(t, "tugg@mac")
	c := h.open(t, t.TempDir())
	defer c.Close()
	added(t, c, api.NewWorker{Name: "mac", Address: "mac", Accounts: []string{"tugg@mac"}})
	r := ask("1")
	r.Environment = api.Environment{System: engine.MacOS, Image: "macos", Install: []api.Install{{Run: "swift package resolve"}}}
	r.Step.Outside = []string{"/usr/bin/sandbox-exec"}
	if _, err := c.Submit(r); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"swift package resolve", r.Step.Command[0]} {
		eventually(t, command+" runs", func() bool { return mac.runs() == 1 })
		var got runner.Step
		text, err := os.ReadFile(filepath.Join(mac.places.Attempt, "step.json"))
		if err := errors.Join(err, json.Unmarshal(text, &got)); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(got.Command, command) || !slices.Equal(got.Outside, r.Step.Outside) {
			t.Errorf("it runs %+v", got)
		}
		mac.end()
	}
}
