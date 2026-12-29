package coordinator

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/step"
)

// What is assumed where nothing was measured. A wrong guess costs time and nothing else.
const (
	usualRun     = 5 * time.Minute
	usualInstall = time.Minute
	busyFor      = 30 * time.Second // until other programs have ended
	lookPatience = 3 * time.Second  // with workers that have not answered, while others have
	busyPatience = 10 * time.Minute // with processors that other programs keep busy
	thinkAgain   = 10 * time.Second // about estimates, while a task waits
	tick         = 500 * time.Millisecond
)

// An option is a worker that can run a task's command, and how long that takes there.
type option struct {
	w       *worker
	need    need
	prepare time.Duration
	effort  effort
	guessed bool // the effort is, because the command never ran anywhere
	warm    bool // it ran there before, so its caches are there
}

// The waiting are the tasks that have not chosen a worker, in the order in which they came.
type waiting struct {
	mu      sync.Mutex
	claims  []*claim
	changed chan struct{} // closed when something changes that a choice depends on
	workers int           // counts how often the list of workers changed
}

// change tells everyone who waits to look again.
func (c *Coordinator) change(workers bool) {
	c.waiting.mu.Lock()
	defer c.waiting.mu.Unlock()
	if workers {
		c.waiting.workers++
	}
	close(c.waiting.changed)
	c.waiting.changed = make(chan struct{})
}

// choose finds the worker on which the task's command ends first, and waits until there is room
// for it (docs/design/assignment.md). The claim is for the command, and has to be released.
func (t *task) choose() (*worker, *claim, error) {
	if there := t.there; there != nil {
		t.there = nil
		return there.wants, there, nil
	}
	mine := &claim{task: t}
	q := &t.c.waiting
	q.mu.Lock()
	at := len(q.claims) // one that chooses again keeps its place
	for at > 0 && q.claims[at-1].task.record.ID > t.record.ID {
		at--
	}
	q.claims = slices.Insert(q.claims, at, mine)
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.claims = without(q.claims, mine)
		q.mu.Unlock()
		t.c.change(false)
	}()
	var options []option
	var err error
	var thought time.Time
	began, seen, said := time.Now(), -1, ""
	for {
		q.mu.Lock()
		changed, workers := q.changed, q.workers
		q.mu.Unlock()
		if workers != seen || time.Since(thought) > thinkAgain {
			if options, err = t.options(); err != nil {
				return nil, nil, err
			}
			seen, thought = workers, time.Now()
		}
		for _, o := range options {
			o.w.look()
		}
		waited := time.Since(began)
		w, why := t.c.pick(mine, options, waited)
		if w != nil {
			return w, mine, t.waits("")
		}
		// The first moments are not worth a word: a connection that broke is back at once.
		if why != "" && why != said && waited > tick {
			said = why
			t.say("%s", why)
		}
		if err := t.waits(why); err != nil {
			return nil, nil, err
		}
		select {
		case <-changed:
		case <-time.After(tick):
		case <-t.ctx.Done():
			return nil, nil, t.cause()
		}
	}
}

// waits records what the task waits for at this moment.
func (t *task) waits(why string) error {
	if t.record.Waits == why {
		return nil
	}
	t.record.Waits = why
	return t.c.ledger.SetTask(t.record)
}

// pick chooses among the options, or says what the claim waits for.
func (c *Coordinator) pick(mine *claim, options []option, waited time.Duration) (w *worker, why string) {
	type candidate struct {
		option
		wait, run, total time.Duration
		busy             bool
		free             int64
	}
	var best *candidate
	var silent []string // each machine once, however many workers it is
	c.waiting.mu.Lock()
	defer c.waiting.mu.Unlock()
	mine.wants = nil
	before := c.waiting.claims[:max(0, slices.Index(c.waiting.claims, mine))]
	for _, o := range options {
		var since time.Time
		if waited < lookPatience {
			since = time.Now().Add(-waited - lookEvery)
		}
		used, known, problem := o.w.seen(since)
		if problem != nil {
			silent = append(silent, fmt.Sprintf("%s does not answer: %v", o.w.Machine(), problem))
			continue
		}
		if !known {
			if waited < lookPatience {
				return nil, ""
			}
			silent = append(silent, o.w.Machine()+" has not answered yet")
			continue
		}
		ahead, accounts := o.w.room.first(before)
		one := candidate{option: o, wait: o.w.room.when(o.w, o.need, ahead)}
		if o.w.atOnce() < maxSteps {
			one.wait = max(one.wait, o.w.room.turn(o.w, before))
		}
		if o.w.IsAccount() && accounts == 0 {
			one.wait = max(one.wait, time.Second) // one that came earlier gets the last account
		}
		one.free, _ = o.w.room.use()
		if one.wait == 0 && taken(used, o.need, o.w, waited) {
			one.wait, one.busy = busyFor, true
			used = load.Load{} // which is over then
		}
		one.run = o.effort.on(o.w, used)
		one.total = one.wait + one.prepare + one.run
		if best == nil {
			best = &one
			continue
		}
		now, close := one.wait == 0, (one.total-best.total).Abs() < min(one.total, best.total)/10
		better := one.total < best.total
		switch {
		case now != (best.wait == 0) && (close || one.guessed): // nobody waits because of a guess
			better = now
		case close: // which counts as equal
			better = one.warm && !best.warm || one.warm == best.warm && one.free > best.free
		}
		if better {
			best = &one
		}
	}
	if best == nil {
		if len(silent) == 0 {
			return nil, ""
		}
		return nil, strings.Join(slices.Compact(silent), "; ") + ". The task waits."
	}
	mine.need, mine.takes, mine.wants = best.need, best.prepare+best.run, best.w
	switch {
	case best.busy:
		return nil, fmt.Sprintf("Waiting for %s, which is busy with other programs.", best.w.Machine())
	case best.wait > 0:
		return nil, waitingFor(best.w)
	case !best.w.room.expect(mine):
		return nil, "" // it is being removed
	}
	return best.w, ""
}

func waitingFor(w *worker) string { return fmt.Sprintf("Waiting for other steps on %s.", w.Machine()) }

// taken says whether other programs leave a machine too little for a step, whatever its owner
// gives to tugg. Processors that are always busy do not keep a step waiting for good, because it
// only gets slower. Without memory, it would harm the others.
func taken(now load.Load, n need, w *worker, waited time.Duration) bool {
	return now.Processors > 0 && now.Idle < n.wants(w)/4 && waited < busyPatience ||
		now.Available > 0 && now.Available < min(n.memory, w.memory())+w.own(n.memory)
}

// wants is how many processors a step can keep busy on a worker.
func (n need) wants(w *worker) float64 {
	if all := w.processors(); n.processors == 0 || n.processors > all {
		return float64(all)
	}
	return float64(n.processors)
}

// options are the workers that can run the task's command.
func (t *task) options() ([]option, error) {
	r := t.request
	workers := t.c.list()
	if len(workers) == 0 {
		return nil, unable{errors.New("there is no worker; add one with: tugg worker add")}
	}
	if r.Step.Containers {
		if !slices.ContainsFunc(workers, (*worker).virtual) { // since an upgrade, perhaps nobody has asked them
			t.c.examine(t.ctx)
			workers = t.c.list()
		}
		if !slices.ContainsFunc(workers, (*worker).virtual) {
			return nil, withoutMachines(t.c.hosts())
		}
	}
	if workers = slices.DeleteFunc(workers, func(w *worker) bool {
		return w.System != r.Environment.System || w.Number > 0 != r.Step.Containers || w.Number > 0 && !w.virtual()
	}); len(workers) == 0 {
		how := "no worker runs containers; add a machine with Docker with: tugg worker add"
		switch r.Environment.System {
		case engine.MacOS:
			how = "no worker is a Mac that runs steps on itself; make one with: tugg worker add <address of the Mac> --macos"
		case engine.MacOSMachine:
			how = "it changes macOS, and no worker is a Mac that has machines for that; prepare one with: tugg worker add <address of the Mac> --macos-machine"
		}
		return nil, unable{errors.New(how)}
	}
	var fit []*worker
	var there []string
	for _, w := range workers {
		if !slices.ContainsFunc(r.Settings.On, func(label string) bool { return !slices.Contains(w.labels(), label) }) {
			fit = append(fit, w)
		}
		if one := fmt.Sprintf("%s (%s)", w.labels()[0], strings.Join(w.labels()[1:], ", ")); !slices.Contains(there, one) {
			there = append(there, one)
		}
	}
	if len(fit) == 0 {
		return nil, unable{fmt.Errorf("no worker is labeled %s; there are %s", strings.Join(r.Settings.On, " and "), strings.Join(there, ", "))}
	}
	if fit = slices.DeleteFunc(fit, func(w *worker) bool { return t.unfit[w.Machine()] != nil }); len(fit) == 0 {
		return nil, unable{errors.Join(slices.Collect(maps.Values(t.unfit))...)}
	}
	largest := slices.MaxFunc(fit, func(a, b *worker) int { return cmp.Compare(a.memory(), b.memory()) })
	if most := largest.memory(); r.Settings.Memory > most {
		return nil, unable{fmt.Errorf("it needs %s of memory, and %s can give it %s", megabytes(r.Settings.Memory), largest.Machine(), megabytes(most))}
	}
	var strongest float64
	for _, w := range fit {
		strongest = max(strongest, w.strength(r.Settings.CPUs))
	}
	var all []option
	for _, w := range fit {
		runs, warm, err := t.measured(w, "run: "+r.Command)
		if err != nil {
			return nil, err
		}
		o := option{w: w, need: w.needOf(runs, r.Settings), warm: warm}
		// One that is too small is left out, if there is one that is not.
		if o.need.memory > w.memory() && largest.memory() > w.memory() {
			continue
		}
		var known bool
		if o.effort, known, err = t.effort(w, "run: "+r.Command, r.Settings.CPUs); err != nil {
			return nil, err
		}
		if !known {
			o.effort = effort{work: usualRun.Seconds() * strongest, processors: need{processors: r.Settings.CPUs}.wants(w)}
			o.guessed = true
		}
		if o.prepare, err = t.preparing(w); err != nil {
			return nil, err
		}
		all = append(all, o)
	}
	image := r.Environment.Image
	if slices.ContainsFunc(all, func(o option) bool { return !o.w.isWithout(image) }) {
		all = slices.DeleteFunc(all, func(o option) bool { return o.w.isWithout(image) })
	}
	t.others = slices.ContainsFunc(all, func(o option) bool { return o.w.Machine() != all[0].w.Machine() })
	return all, nil
}

// labels are what a task can ask for: the worker's name, its architecture, and what its owner
// has given to it.
func (w *worker) labels() []string {
	return append([]string{w.Machine(), w.Architecture}, w.room.given.Load().Labels...)
}

// measured returns earlier runs of a step: those on this worker, or if there are none, those on
// others.
func (t *task) measured(w *worker, name string) (runs []ledger.Attempt, here bool, err error) {
	runs, err = t.c.ledger.Measured(scope(t.request), name, w.Name, measuredRuns)
	if err != nil || len(runs) > 0 {
		return runs, true, err
	}
	runs, err = t.c.ledger.Measured(scope(t.request), name, "", measuredRuns)
	return runs, false, err
}

// An effort is what a step takes wherever it runs, as its earlier runs have shown. A run that took
// long because its machine was busy says little about the step, and nothing about the machine.
type effort struct {
	waits      time.Duration // in which it does not even keep one processor busy
	work       float64       // seconds of a processor, times the speed of that processor
	processors float64       // that it keeps busy while it works
}

// effort says what a step takes on a worker, if it ever ran. Where it ran before, it finds its
// caches, so it is compared with runs that found theirs too.
func (t *task) effort(w *worker, name string, limit int) (e effort, known bool, err error) {
	here, err := t.c.ledger.Measured(scope(t.request), name, w.Name, measuredRuns)
	if err != nil {
		return e, false, err
	}
	first := len(here) == 0
	runs, err := t.c.ledger.Runs(scope(t.request), name, first, measuredRuns)
	if err == nil && len(runs) == 0 {
		runs, err = t.c.ledger.Runs(scope(t.request), name, !first, measuredRuns)
	}
	if err != nil || len(runs) == 0 {
		return e, false, err
	}
	var work []float64
	e.processors = 1
	for _, a := range runs {
		speed := w.speed()
		if from := t.c.worker(a.Worker); from != nil {
			speed = from.speed()
		}
		u := a.Ending.Usage
		work = append(work, u.Processor.Seconds()*speed)
		if u.Duration > 0 {
			// The most counts, because it gets fewer when others keep them busy.
			e.processors = max(e.processors, u.Processor.Seconds()/u.Duration.Seconds())
		}
	}
	if limit > 0 {
		e.processors = min(e.processors, float64(limit))
	}
	e.work = middle(work)
	// The network is not as fast everywhere.
	if slices.ContainsFunc(here, func(a ledger.Attempt) bool { return a.Ending.Network.Used() }) {
		runs = here
	}
	var waits []time.Duration
	for _, a := range runs {
		waits = append(waits, max(0, a.Ending.Usage.Duration-a.Ending.Usage.Processor))
	}
	e.waits = middle(waits)
	return e, true, nil
}

func middle[T cmp.Ordered](all []T) T {
	return slices.Sorted(slices.Values(all))[len(all)/2]
}

// on says how long the step takes on a worker of which so much is free. What other programs do
// makes it up to four times as long, since they do not go on for ever. Differences below a second
// are no reason to prefer one worker.
func (e effort) on(w *worker, now load.Load) time.Duration {
	n := min(e.processors, float64(w.processors()))
	if now.Processors > 0 {
		n = min(n, max(now.Idle, n/4))
	}
	return max(e.waits+time.Duration(e.work/(w.speed()*n)*float64(time.Second)), time.Second)
}

// preparing says how long it takes to make what a worker lacks of the environment.
func (t *task) preparing(w *worker) (time.Duration, error) {
	want := t.request.Environment
	missing := len(want.Install)
	image, err := t.c.ledger.Image(want.Image, w.Architecture)
	if w.OnMac() {
		image, err = w.offered(want.Image)
	}
	if err != nil && !errors.Is(err, ledger.ErrUnknown) {
		return 0, err
	}
	if err == nil {
		stages := t.stages(image.Pinned, w.Architecture)
		for missing > 0 {
			there, err := t.c.ledger.HasEnvironment(w.Name, stages[missing].id.Short())
			if err != nil {
				return 0, err
			}
			if there {
				break
			}
			missing--
		}
		missing = len(want.Install) - missing
	}
	var all time.Duration
	for _, in := range want.Install[len(want.Install)-missing:] {
		e, known, err := t.effort(w, "install: "+in.Run, 0)
		if err != nil {
			return 0, err
		}
		if known {
			all += e.on(w, load.Load{})
		} else {
			all += usualInstall
		}
	}
	return all, nil
}

// stages are the image and what each install command makes of it.
func (t *task) stages(pinned, architecture string) []base {
	all := []base{{id: step.Base(pinned, architecture)}}
	all[0].source.Image = pinned
	for _, in := range t.request.Environment.Install {
		one := base{id: step.Installed(all[len(all)-1].id, in.Run, in.Files)}
		one.source.Environment = one.id.Short()
		all = append(all, one)
	}
	return all
}
