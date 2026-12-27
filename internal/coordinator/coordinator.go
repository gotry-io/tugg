// Package coordinator keeps the queue, the record of every attempt, the results and the files,
// and has steps run on workers (docs/design/attempts.md, docs/design/assignment.md).
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/store"
)

// Options say what a coordinator works with.
type Options struct {
	Dir string // for its records and files

	// Connect reaches the engine of a worker.
	Connect func(context.Context, ledger.Worker) (engine.Engine, error)

	// Discover finds the engine's socket on a machine.
	Discover func(ctx context.Context, worker string) (socket string, err error)

	// Runner returns the program for the containers of a processor architecture.
	Runner func(architecture string) ([]byte, error)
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

	mu      sync.Mutex
	workers map[string]*worker
	tasks   map[int64]*task // that have not ended
	making  map[string]chan struct{}
}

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
	c.ctx, c.stop = context.WithCancelCause(context.Background())
	if err := c.resume(); err != nil {
		return nil, errors.Join(err, c.Close())
	}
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
	open, err := c.ledger.Open()
	if err != nil {
		return err
	}
	for _, record := range open {
		request, err := c.ledger.Request(record.ID)
		if err != nil {
			return err
		}
		if err := c.start(record, request); err != nil {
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
	record, first, err := c.ledger.NewTask(r)
	if err != nil || !first {
		return record, err
	}
	if err := c.start(record, r); err != nil {
		record.State, record.Reason, record.Ended = api.Unable, err.Error(), time.Now().UTC()
		_, ending := c.ledger.EndTask(record)
		return api.Task{}, errors.Join(err, ending)
	}
	return record, nil
}

func (c *Coordinator) start(record api.Task, r api.Request) error {
	j, err := openJournal(c.journalPath(record.ID))
	if err != nil {
		return err
	}
	t := &task{c: c, record: record, request: r, journal: j}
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

// Of what a worker has, its owner keeps a processor and a quarter of the memory, unless the
// owner says something else.
func offer(m engine.Machine) (processors int, memory int64) {
	return max(1, m.Processors-1), m.Memory / 4 * 3
}

// AddWorker looks at a machine and records it as a worker.
func (c *Coordinator) AddWorker(ctx context.Context, w api.Worker) (api.Worker, error) {
	c.mu.Lock()
	for name := range c.workers {
		if name != w.Name {
			c.mu.Unlock()
			return w, fmt.Errorf("this version of tugg uses one worker, and that is %s; remove it first", name)
		}
	}
	c.mu.Unlock()
	socket, err := c.Discover(ctx, w.Name)
	if err != nil {
		return w, err
	}
	record := ledger.Worker{Name: w.Name, Socket: socket}
	link, err := c.Connect(ctx, record)
	if err != nil {
		return w, err
	}
	defer link.Close()
	m, err := link.Describe(ctx)
	if err != nil {
		return w, err
	}
	record.Architecture, record.HasProcessors, record.HasMemory = m.Architecture, m.Processors, m.Memory
	record.Processors, record.Memory = offer(m)
	if w.Processors > 0 {
		record.Processors = w.Processors
	}
	if w.Memory > 0 {
		record.Memory = w.Memory
	}
	if record.Processors > m.Processors || record.Memory > m.Memory {
		return w, fmt.Errorf("containers on %s can have %d processors and %s of memory, not more", w.Name, m.Processors, megabytes(m.Memory))
	}
	if _, err := c.Runner(m.Architecture); err != nil {
		return w, err
	}
	if err := c.ledger.SetWorker(record); err != nil {
		return w, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.workers[w.Name]; old != nil && old.busy() {
		return w, fmt.Errorf("%s runs a step; the change is used when the coordinator starts again", w.Name)
	}
	c.workers[w.Name] = newWorker(c, record)
	return c.workers[w.Name].describe(), nil
}

func (w *worker) busy() bool {
	w.room.mu.Lock()
	defer w.room.mu.Unlock()
	return w.room.steps > 0 || len(w.room.queue) > 0
}

func (w *worker) describe() api.Worker {
	a := api.Worker{
		Name: w.Name, Architecture: w.Architecture, Processors: w.Processors, Memory: w.Memory,
		HasProcessors: w.HasProcessors, HasMemory: w.HasMemory,
	}
	a.AwaySince, a.Problem = w.whereabouts()
	w.room.mu.Lock()
	defer w.room.mu.Unlock()
	a.Running = w.room.steps
	return a
}

// Workers lists the workers.
func (c *Coordinator) Workers() []api.Worker {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := []api.Worker{}
	for _, w := range c.workers {
		all = append(all, w.describe())
	}
	return all
}

// RemoveWorker deletes everything of tugg on a worker and forgets it.
func (c *Coordinator) RemoveWorker(ctx context.Context, name string) error {
	c.mu.Lock()
	w := c.workers[name]
	c.mu.Unlock()
	if w == nil {
		return fmt.Errorf("%s is not a worker", name)
	}
	if w.busy() {
		return fmt.Errorf("%s runs a step; wait for its end or cancel it", name)
	}
	link, release, err := w.connected(ctx)
	if err != nil {
		return fmt.Errorf("%s has to answer, because what tugg has placed there is removed: %w", name, err)
	}
	defer w.drop(link)
	defer release()
	for _, kind := range []engine.Kind{engine.KindTalk, engine.KindAttempt, engine.KindVolume, engine.KindEnvironment, engine.KindImage} {
		items, err := link.List(ctx)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.Kind == kind {
				if err := link.Remove(ctx, item); err != nil {
					return err
				}
			}
		}
	}
	if err := c.ledger.RemoveWorker(name); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.workers, name)
	return nil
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
