// Package coordinator keeps the queue, the record of every attempt, the results and the files,
// and has steps run on workers (docs/design/attempts.md, docs/design/assignment.md).
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/store"
)

// Options say what a coordinator works with.
type Options struct {
	Dir string // for its records and files

	// Connect reaches a worker.
	Connect func(context.Context, ledger.Worker) (Machine, error)

	// Discover finds out how the engine for containers on the machine with this address is reached,
	// and records that. The error is ErrNoContainers if there is none.
	Discover func(context.Context, *ledger.Worker) error

	// Virtual reaches what starts virtual machines on a worker. Without it, there are none.
	Virtual func(context.Context, ledger.Worker) (Virtual, error)

	// Runner returns the program for a system and a processor architecture, as Go names them.
	Runner func(system, architecture string) ([]byte, error)
}

// A Machine is a connection to a worker.
type Machine interface {
	engine.Engine
	Load(context.Context) (load.Load, error)
}

// A Coordinator runs tasks until it is closed.
type Coordinator struct {
	Options
	ledger *ledger.Ledger
	store  *store.Store
	lock   *os.File
	ctx    context.Context
	stop   context.CancelCauseFunc
	all    sync.WaitGroup
	pause  time.Duration // before a registry is asked for the second time

	mu      sync.Mutex
	workers map[string]*worker
	tasks   map[int64]*task // that have not ended
	making  map[string]chan struct{}

	changing sync.Mutex // held while a worker is added or removed
	giving   sync.Mutex // held while workers get what the owner says
	waiting  waiting
}

// ErrNoContainers says that a machine has nothing to run containers with.
var ErrNoContainers = errors.New("it runs no containers")

var (
	errClosed   = errors.New("the coordinator is being stopped")
	errCanceled = errors.New("canceled")
)

// Open starts a coordinator. Tasks that had not ended go on.
func Open(o Options) (*Coordinator, error) {
	if err := os.MkdirAll(filepath.Join(o.Dir, "tasks"), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(o.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("a coordinator runs already with %s", o.Dir), lock.Close())
	}
	files, err := store.Open(filepath.Join(o.Dir, "files"))
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	records, err := ledger.Open(filepath.Join(o.Dir, "records.db"))
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	c := &Coordinator{
		Options: o, ledger: records, store: files, lock: lock,
		workers: map[string]*worker{}, tasks: map[int64]*task{}, making: map[string]chan struct{}{},
	}
	c.pause = time.Second
	c.waiting.changed = make(chan struct{})
	c.ctx, c.stop = context.WithCancelCause(context.Background())
	if err := c.resume(); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	c.all.Go(c.keepConfigured)
	return c, nil
}

func (c *Coordinator) resume() error {
	known, err := c.ledger.Workers()
	if err != nil {
		return err
	}
	for _, w := range known {
		c.workers[w.Name] = newWorker(c, w)
	}
	c.shareRooms()
	for _, w := range known {
		c.know(c.machines(c.workers[w.Name], w.Virtual))
	}
	for _, w := range known {
		if w.Beside == "" {
			give(c.together(c.workers[w.Name]), w.Said)
		}
	}
	_, _ = c.configure() // if that is wrong, what was said last counts
	open, err := c.ledger.Open()
	if err != nil {
		return err
	}
	// What runs already keeps its room before any task that waits looks for some.
	there, requests := map[int64]*claim{}, map[int64]api.Request{}
	for _, record := range open {
		if requests[record.ID], err = c.ledger.Request(record.ID); err != nil {
			return err
		}
		going, err := c.ledger.Going(record.ID)
		if err != nil {
			return err
		}
		// What makes the disk for virtual machines is not on the worker that the task has chosen.
		if w := c.workers[going.Worker]; w != nil && requests[record.ID].Step.Containers == (w.Number > 0) {
			there[record.ID] = &claim{wants: w, need: need{memory: going.Memory}, limit: going.Memory}
			w.room.expect(there[record.ID])
		}
	}
	for _, record := range open {
		if err := c.start(record, requests[record.ID], there[record.ID]); err != nil {
			return err
		}
	}
	return nil
}

// Close stops the coordinator. What runs on workers goes on, and is found again by the next one.
func (c *Coordinator) Close() error {
	c.stop(errClosed)
	c.all.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.workers {
		w.mu.Lock()
		if w.link != nil {
			w.link.Close()
			w.link = nil
		}
		w.mu.Unlock()
	}
	return errors.Join(c.ledger.Close(), c.lock.Close())
}

func (c *Coordinator) journalPath(task int64) string {
	return filepath.Join(c.Dir, "tasks", strconv.FormatInt(task, 10))
}

// Submit records a task and starts it. The files it names have to be there. A request that comes
// a second time, because the answer to the first one was lost, does not make another task.
func (c *Coordinator) Submit(r api.Request) (api.Task, error) {
	if err := c.check(r); err != nil {
		return api.Task{}, err
	}
	if _, err := c.configure(); err != nil {
		return api.Task{}, err
	}
	record, first, err := c.ledger.NewTask(r)
	if err != nil || !first {
		return record, err
	}
	if err := c.start(record, r, nil); err != nil {
		record.State, record.Reason, record.Ended = api.Unable, err.Error(), time.Now().UTC()
		_, ending := c.ledger.EndTask(record)
		return api.Task{}, errors.Join(err, ending)
	}
	return record, nil
}

// start works on a task. The claim is that of an attempt from before a restart, if there is one.
func (c *Coordinator) start(record api.Task, r api.Request, there *claim) error {
	j, err := openJournal(c.journalPath(record.ID))
	if err != nil {
		return err
	}
	t := &task{c: c, record: record, request: r, journal: j, there: there}
	if there != nil {
		room := there.wants.room // in which others see it already
		room.mu.Lock()
		there.task = t
		room.mu.Unlock()
	}
	t.ctx, t.cancel = context.WithCancelCause(c.ctx)
	c.mu.Lock()
	c.tasks[record.ID] = t
	c.mu.Unlock()
	canceled, err := c.ledger.Canceled(record.ID) // now, because from here on Cancel finds the task
	if err != nil {
		c.mu.Lock()
		delete(c.tasks, record.ID)
		c.mu.Unlock()
		return errors.Join(err, j.file.Close())
	}
	if canceled {
		t.cancel(errCanceled)
	}
	c.all.Go(func() {
		t.run()
		c.mu.Lock()
		delete(c.tasks, record.ID)
		c.mu.Unlock()
		t.journal.end()
		t.cancel(nil)
		t.journal.file.Close()
	})
	return nil
}

// know adds workers to those that tasks can choose. Must be called with mu held.
func (c *Coordinator) know(all []*worker) {
	for _, one := range all {
		c.workers[one.Name] = one
	}
}

// worker returns a worker, nil if there is none with this name.
func (c *Coordinator) worker(name string) *worker {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.workers[name]
}

// list returns the workers by name.
func (c *Coordinator) list() []*worker {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.SortedFunc(maps.Values(c.workers), func(a, b *worker) int { return strings.Compare(a.Name, b.Name) })
}

// hosts returns the workers that stand for a machine, without the accounts and virtual machines there.
func (c *Coordinator) hosts() []*worker {
	return slices.DeleteFunc(c.list(), func(w *worker) bool { return w.Beside != "" })
}

func (c *Coordinator) task(id int64) *task {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tasks[id]
}

// Cancel ends a task. It does not wait for that. It is recorded first, so the next coordinator
// ends the task if this one does not come to it.
func (c *Coordinator) Cancel(id int64) error {
	if err := c.ledger.CancelTask(id); err != nil {
		return err
	}
	if t := c.task(id); t != nil {
		t.cancel(errCanceled)
	}
	return nil
}

// Events passes on what a task has said, and with a task that runs, what it says until it ends.
func (c *Coordinator) Events(ctx context.Context, id int64, each func(api.Event) error) error {
	var j *journal
	if t := c.task(id); t != nil {
		j = t.journal
	}
	if _, err := c.ledger.Task(id); err != nil {
		return err
	}
	if err := follow(ctx, c.journalPath(id), j, each); err != nil {
		return err
	}
	record, err := c.ledger.Task(id)
	if err != nil {
		return err
	}
	if !record.State.Ended() {
		return errClosed
	}
	return each(api.Event{Kind: api.EventEnd, Task: &record})
}

// makingOnly lets one task at a time make an environment, while others that need it wait.
func (c *Coordinator) makingOnly(ctx context.Context, name string) (func(), error) {
	for {
		c.mu.Lock()
		busy := c.making[name]
		if busy == nil {
			mine := make(chan struct{})
			c.making[name] = mine
			c.mu.Unlock()
			return func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				delete(c.making, name)
				close(mine)
			}, nil
		}
		c.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

const (
	environmentsKept = 30
	environmentsFor  = 14 * 24 * time.Hour
)

// tidy removes environments that were not used for long, and the oldest of many.
func (c *Coordinator) tidy(ctx context.Context, w *worker, link engine.Engine) error {
	old, err := c.ledger.Unused(w.Name, time.Now().Add(-environmentsFor), environmentsKept)
	if err != nil {
		return err
	}
	for _, id := range old {
		if err := link.Remove(ctx, engine.Item{Kind: engine.KindEnvironment, ID: id}); err != nil {
			return err
		}
		if err := c.ledger.ForgetEnvironment(w.Name, id); err != nil {
			return err
		}
	}
	return nil
}
