package coordinator

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/virtual"
)

const (
	maxSteps     = 16                     // at once on one worker
	idle         = time.Minute            // after which a connection nobody uses is closed
	answerTime   = 45 * time.Second       // a busy laptop can take this long
	shortestWait = 500 * time.Millisecond // between two attempts to reach a worker
	longestWait  = 15 * time.Second
	steady       = 2 * time.Second  // after which an operation that fails counts as one that had begun well
	patience     = 2 * time.Second  // before a person is told
	tries        = 4                // of an operation that fails although the worker answers
	lacksFor     = 10 * time.Minute // until a registry is tried again that did not answer
	lookEvery    = 5 * time.Second
	lookCounts   = 2 * longestWait // for a choice; after that, nothing is known
)

// A worker is a machine and the connection to it, which exists while it is needed.
type worker struct {
	ledger.Worker
	c     *Coordinator
	host  *worker // where a virtual machine is, and otherwise this one
	room  *room
	mu    sync.Mutex // held while connecting
	link  *link
	turn  string // for which a virtual machine may run
	users int
	quiet *time.Timer
	gone  context.Context // ends when it is not a worker any more
	leave context.CancelCauseFunc

	state   sync.Mutex
	away    time.Time // since when it has not answered
	problem string
	looking bool
	looked  time.Time     // when the last look ended
	unseen  error         // why the last look saw nothing
	pause   time.Duration // before the next look
	load    load.Load
	pace    float64              // how fast one processor is
	stray   bool                 // a virtual machine may run there that nobody needs
	without map[string]time.Time // images that it could not get, until when that counts
	images  []string             // of a Mac, when it was connected
	note    string               // for its owner, from the same moment
	slots   map[string]time.Time // when files can be placed in one again, if that is not long ago

	// For all workers on a machine, the one that stands for it has these.
	disk   disk
	tidied time.Time // when somebody last began with that
	over   bool      // after that, there was still too much

	tidying sync.Mutex // held while what is too much is deleted
	keeping sync.Mutex // held while something is deleted, and while a task says what it needs

	measuring sync.Mutex // held while this version of the runner finds out what the machine can
	measured  bool
}

// lacks notes whether the worker can get an image from its registry.
func (w *worker) lacks(image string, it bool) {
	w = w.host
	w.state.Lock()
	defer w.state.Unlock()
	if !it {
		delete(w.without, image)
		return
	}
	if w.without == nil {
		w.without = map[string]time.Time{}
	}
	w.without[image] = time.Now().Add(lacksFor)
}

func (w *worker) isWithout(image string) bool {
	w = w.host
	w.state.Lock()
	defer w.state.Unlock()
	return time.Now().Before(w.without[image]) || w.OnMac() && !engine.Offers(w.images, image)
}

// offered is the image of a Mac that fits a name, as far as is known.
func (w *worker) offered(name string) (ledger.Image, error) {
	w.state.Lock()
	defer w.state.Unlock()
	for _, one := range w.images {
		if engine.Offers([]string{one}, name) {
			return ledger.Image{Pinned: one}, nil
		}
	}
	return ledger.Image{}, ledger.ErrUnknown
}

// runner is the program that does tugg's part there.
func (w *worker) runner() ([]byte, error) { return w.c.runnerFor(w.Worker) }

func (c *Coordinator) runnerFor(w ledger.Worker) ([]byte, error) {
	system := "linux"
	if w.OnMac() {
		system = "darwin"
	}
	return c.Runner(system, w.Architecture)
}

func slotName(project string, slot int) string { return project + " " + strconv.Itoa(slot) }

// left notes that a slot is free. A tool that finds its cache there may take a file for the one of
// the last step because it has the same size and was written in the same second, as mypy does.
// So the files of the next step are placed in another second.
func (w *worker) left(project string, slot int, e result) {
	ready := time.Now().Add(time.Second)
	if e.Ending != nil {
		ready = ready.Add(-e.Ending.Usage.Duration)
	}
	w.state.Lock()
	defer w.state.Unlock()
	for name, at := range w.slots {
		if time.Since(at) > 0 {
			delete(w.slots, name)
		}
	}
	if w.slots == nil {
		w.slots = map[string]time.Time{}
	}
	w.slots[slotName(project, slot)] = ready
}

// settle waits until files can be placed in a slot.
func (w *worker) settle(ctx context.Context, project string, slot int) error {
	w.state.Lock()
	ready := w.slots[slotName(project, slot)]
	w.state.Unlock()
	select {
	case <-time.After(time.Until(ready)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A link is one connection to a machine. Two links are the same if their pointers are.
type link struct {
	Machine
	virtual Virtual // that has started it, if it is a virtual one
}

func (l *link) Close() error {
	err := l.Machine.Close()
	if l.virtual != nil {
		err = errors.Join(err, l.virtual.Close())
	}
	return err
}

// errGone is returned for a machine that is not a worker any more.
var errGone = errors.New("the machine was removed from the workers")

// errOff is returned for a virtual machine to which nobody is connected.
var errOff = errors.New("the virtual machine is not in use")

func newWorker(c *Coordinator, w ledger.Worker) *worker {
	one := &worker{Worker: w, c: c, pace: w.Speed, images: w.Images, note: w.Note, stray: true}
	one.host = one
	one.room = newRoom(func(do func(context.Context)) { c.all.Go(func() { do(c.ctx) }) })
	if w.IsAccount() {
		one.room.accounts = 1
	}
	give([]*worker{one}, w.Said)
	one.gone, one.leave = context.WithCancelCause(context.Background()) // not of the coordinator, whose end is another matter
	return one
}

// within returns a context that ends, too, when the machine is not a worker any more.
func (w *worker) within(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(w.gone, func() { cancel(context.Cause(w.gone)) })
	return ctx, func() { stop(); cancel(nil) }
}

func (w *worker) speed() float64 {
	w = w.host
	w.state.Lock()
	defer w.state.Unlock()
	return max(w.pace, 1)
}

// remeasure measures the speed again after an upgrade of tugg, since what two versions measure
// cannot be compared. It also finds out whether the machine can start virtual ones, which get what tugg uses
// there already. If that fails, what was known counts until the coordinator starts again.
func (w *worker) remeasure(ctx context.Context, link *link) {
	w.measuring.Lock()
	defer w.measuring.Unlock()
	if w.measured {
		return
	}
	w.measured = true
	record := w.Worker
	if w.c.measureSpeed(ctx, link, &record) != nil || record.MeasuredBy == w.MeasuredBy {
		return
	}
	if !w.OnMac() && w.Virtual == 0 {
		has, err := w.c.hasMemoryForMachines(ctx, record)
		if err != nil {
			return
		}
		if has > 0 {
			for _, one := range w.c.together(w) {
				record.Virtual = max(record.Virtual, one.UsualMemory)
			}
		}
	}
	if w.c.ledger.SetMeasured(record) != nil {
		return
	}
	w.state.Lock()
	w.pace = record.Speed
	w.state.Unlock()
	if w.Virtual > 0 || record.Virtual == 0 {
		return
	}
	w.c.giving.Lock()
	defer w.c.giving.Unlock()
	w.c.mu.Lock()
	there := w.c.workers[w.Name] == w // and nobody has removed it meanwhile
	if there {
		w.c.know(w.c.machines(w, record.Virtual))
	}
	w.c.mu.Unlock()
	if there {
		give(w.c.together(w), w.room.given.Load().Said)
	}
	w.c.change(true)
}

func (w *worker) isMeasured() bool {
	w.measuring.Lock()
	defer w.measuring.Unlock()
	return w.measured
}

// examine finds out about each worker what this version of tugg wants to know, as far as they answer.
func (c *Coordinator) examine(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	var asking sync.WaitGroup
	for _, w := range c.hosts() {
		asking.Go(func() {
			if link, release, err := w.connected(ctx); err == nil {
				w.remeasure(ctx, link)
				release()
			}
		})
	}
	asking.Wait()
}

// strength is what so many of the processors do together, zero standing for all.
func (w *worker) strength(processors int) float64 {
	if all := w.processors(); processors == 0 || processors > all {
		processors = all
	}
	return w.speed() * float64(processors)
}

// look reads in the background how busy the machine is, unless that is known.
func (w *worker) look() {
	w = w.host
	w.state.Lock()
	defer w.state.Unlock()
	if w.looking || time.Since(w.looked) < w.pause || w.c.ctx.Err() != nil {
		return
	}
	w.looking = true
	w.c.all.Go(func() {
		ctx, done := w.within(w.c.ctx)
		defer done()
		ctx, cancel := context.WithTimeout(ctx, answerTime)
		defer cancel()
		var now load.Load
		var err error
		for range 2 { // the connection can have broken since it was used, and the machine still be there
			var link *link
			var release func()
			if link, release, err = w.connected(ctx); err != nil {
				break
			}
			if now, err = link.Load(ctx); err == nil {
				w.remeasure(ctx, link)
			}
			release()
			if err == nil {
				break
			}
			w.drop(link)
		}
		if err != nil {
			w.setAway(err)
		} else {
			w.setHere()
			w.endStrays()
			w.c.sawDisk(w, now)
		}
		w.state.Lock()
		failed := w.pause
		if w.unseen == nil {
			failed = 0
		}
		w.looking, w.looked, w.unseen, w.load = false, time.Now(), err, now
		if err == nil {
			w.pause = lookEvery
		} else {
			w.pause = min(max(failed*2, shortestWait), longestWait)
		}
		w.state.Unlock()
		w.c.change(false)
	})
}

// lookNow looks, however short ago the last time was, and says what it sees if that comes soon.
func (w *worker) lookNow(ctx context.Context) (now load.Load, known bool) {
	w = w.host
	ctx, cancel := context.WithTimeout(ctx, lookPatience)
	defer cancel()
	began := time.Now()
	for ctx.Err() == nil {
		if now, known, problem := w.seen(began); known || problem != nil {
			return now, known
		}
		w.state.Lock()
		w.pause = 0
		w.state.Unlock()
		w.look()
		time.Sleep(20 * time.Millisecond)
	}
	return load.Load{}, false
}

// seen returns what the last look saw, if that is not long ago, and was not before the given time.
// That a machine did not answer counts anyway: it is asked again after a while, and nobody waits
// for that.
func (w *worker) seen(since time.Time) (now load.Load, known bool, problem error) {
	w = w.host
	w.state.Lock()
	defer w.state.Unlock()
	if time.Since(w.looked) > lookCounts || w.unseen == nil && w.looked.Before(since) {
		return load.Load{}, false, nil
	}
	return w.load, w.unseen == nil, w.unseen
}

// connected returns a connection. release has to be called when it is not used any more.
func (w *worker) connected(ctx context.Context) (e *link, release func(), err error) {
	return w.connect(ctx, true)
}

// watched returns a connection to look after what runs already. A virtual machine is not started for that.
func (w *worker) watched(ctx context.Context) (e *link, release func(), err error) {
	return w.connect(ctx, w.Number == 0)
}

func (w *worker) connect(ctx context.Context, start bool) (e *link, release func(), err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.gone.Err() != nil {
		return nil, nil, context.Cause(w.gone)
	}
	if w.link == nil {
		if !start {
			return nil, nil, errOff
		}
		time := answerTime
		if w.Number > 0 {
			time = virtualTime
		}
		ctx, cancel := context.WithTimeout(ctx, time)
		defer cancel()
		e, err := w.open(ctx)
		if err != nil {
			return nil, nil, err
		}
		if err := w.c.sweep(ctx, w.Name, e, true); err != nil {
			return nil, nil, errors.Join(err, e.Close())
		}
		if w.OnMac() { // whose owner can have updated something
			m, err := e.Describe(ctx)
			if err != nil {
				return nil, nil, errors.Join(err, e.Close())
			}
			w.state.Lock()
			w.images, w.note = m.Images, m.Note
			w.state.Unlock()
		}
		w.link = e
	}
	if w.quiet != nil {
		w.quiet.Stop()
	}
	w.users++
	mine := w.link
	return mine, sync.OnceFunc(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.users--
		if w.users == 0 && w.link == mine {
			w.quiet = time.AfterFunc(idle, func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				if w.users == 0 && w.link == mine {
					w.link.Close()
					w.link = nil
				}
			})
		}
	}), nil
}

// drop closes a connection that does not work, so the next user makes a new one.
func (w *worker) drop(old *link) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.link == old {
		w.link.Close()
		w.link = nil
	}
}

func (w *worker) setAway(err error) {
	w.state.Lock()
	defer w.state.Unlock()
	if w.away.IsZero() {
		w.away = time.Now().UTC()
	}
	w.problem = err.Error()
}

func (w *worker) setHere() {
	w.state.Lock()
	defer w.state.Unlock()
	w.away, w.problem = time.Time{}, ""
}

// final are errors that do not go away by trying again.
func final(err error) bool {
	for _, one := range []error{engine.ErrUnknown, engine.ErrRunning, engine.ErrNoImage, engine.ErrFull, virtual.ErrLacking, errStop, errGone} {
		if errors.Is(err, one) {
			return true
		}
	}
	return false
}

// errStop marks an error of our own inside an operation, which is no fault of the worker.
var errStop = errors.New("the operation cannot be completed")

// do runs an operation, which has to be one that can be repeated. While the worker does not
// answer, it waits, however long that takes: a closed laptop comes back. If its owner says that it
// will not, the error is errGone.
func (w *worker) do(ctx context.Context, say func(string, ...any), operation func(context.Context, engine.Engine) error) error {
	ctx, done := w.within(ctx)
	defer done()
	pause := shortestWait
	failures := 0
	told := false
	var silent time.Time // since when, for this operation
	for {
		link, release, err := w.connected(ctx)
		if err == nil {
			w.setHere()
			pause, silent = shortestWait, time.Time{}
			if told {
				told = false
				say("%s answers again.", w.Machine())
			}
			began := time.Now()
			err = operation(ctx, link)
			if errors.Is(context.Cause(ctx), errGone) && err != nil {
				err = errGone
			}
			if err == nil || final(err) || ctx.Err() != nil {
				release()
				return err
			}
			if time.Since(began) > steady {
				failures = 0
			}
			asking, cancel := context.WithTimeout(ctx, answerTime)
			_, gone := link.Describe(asking)
			cancel()
			release()
			if gone == nil {
				if failures++; failures >= tries {
					return err
				}
				pause = shortestWait << failures
			} else {
				w.drop(link)
				w.setAway(err)
				silent = time.Now()
			}
		} else if final(err) {
			return err
		} else if errors.Is(err, virtual.ErrFailed) { // the worker answers, and its virtual machine does not start
			if failures++; failures >= tries {
				return err
			}
			pause = shortestWait << failures
		} else {
			if silent.IsZero() {
				silent = time.Now()
			}
			// Why there is no connection says more than how the last one broke.
			w.setAway(err)
			if !told && time.Since(silent) > patience && ctx.Err() == nil {
				told = true
				say("%s does not answer: %v. The task waits.", w.Machine(), err)
			}
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		pause = min(pause*2, longestWait)
	}
}

// attemptName is what an attempt and its volume are called on a worker.
func attemptName(id int64) string { return "a" + strconv.FormatInt(id, 10) }

var attemptNames = regexp.MustCompile(`^a[0-9]+$`)

// sweep removes what a stopped coordinator, or a broken connection, has left on a worker:
// containers and volumes of attempts that have a result and, on a new connection, all short
// containers.
func (c *Coordinator) sweep(ctx context.Context, worker string, e engine.Engine, talks bool) error {
	items, err := e.List(ctx)
	if err != nil {
		return err
	}
	// Only now, because an attempt is recorded before anything of it is on the worker.
	active, err := c.ledger.Active(worker)
	if err != nil {
		return err
	}
	slices.SortStableFunc(items, func(a, b engine.Item) int { // a volume goes after its container
		if (a.Kind == engine.KindVolume) == (b.Kind == engine.KindVolume) {
			return 0
		} else if a.Kind == engine.KindVolume {
			return 1
		}
		return -1
	})
	for _, item := range items {
		old := talks && item.Kind == engine.KindTalk ||
			(item.Kind == engine.KindAttempt || item.Kind == engine.KindVolume && attemptNames.MatchString(item.ID)) &&
				!slices.ContainsFunc(active, func(a ledger.Attempt) bool { return attemptName(a.ID) == item.ID })
		if old {
			if err := e.Remove(ctx, item); err != nil {
				return err
			}
		}
	}
	return nil
}
