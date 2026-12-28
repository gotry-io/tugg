package coordinator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

const (
	leastMemory = 256 << 20 // for a worker to be of use
	nowTime     = 4 * time.Second
)

// Of what containers on a machine can have, its owner keeps a processor and a quarter of the
// memory. Where the owner's programs use more than that already, tugg gets nine tenths of what
// they leave.
func offer(m engine.Machine, now load.Load) (processors int, memory int64) {
	memory = m.Memory / 4 * 3
	if now.Available > 0 {
		memory = min(memory, now.Available/10*9)
	}
	return max(1, m.Processors-1), memory
}

// Names and labels are words that need no quotes anywhere.
var word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,62}$`)

func checkWorker(w api.Worker) error {
	for _, one := range append([]string{w.Name}, w.Labels...) {
		if !word.MatchString(one) {
			return fmt.Errorf("%q cannot be the name or a label of a worker; it needs letters, digits, dots and hyphens", one)
		}
	}
	if w.Address == "" || w.Memory < 0 || w.Processors < 0 {
		return errors.New("a worker has an address, and no negative limit")
	}
	return nil
}

// AddWorker looks at a machine and records it as a worker. For one that is a worker already, it
// sets everything anew.
func (c *Coordinator) AddWorker(ctx context.Context, w api.Worker) (api.Worker, error) {
	if err := checkWorker(w); err != nil {
		return w, err
	}
	c.changing.Lock()
	defer c.changing.Unlock()
	old := c.worker(w.Name)
	if old != nil {
		if old.Address != w.Address {
			return w, fmt.Errorf("%s is the name of the worker at %s; give this one another with --name", w.Name, old.Address)
		}
		if err := c.closed(old); err != nil {
			return w, err
		}
	}
	added, err := c.addWorker(ctx, w, old)
	if err != nil {
		if old != nil {
			old.room.open()
		}
		return w, err
	}
	c.mu.Lock()
	c.workers[w.Name] = added
	c.mu.Unlock()
	if old != nil {
		old.quit()
	}
	c.change(true)
	return added.describe(), nil
}

func (c *Coordinator) addWorker(ctx context.Context, w api.Worker, old *worker) (*worker, error) {
	record := ledger.Worker{Name: w.Name, Address: w.Address, Labels: w.Labels}
	if err := c.Discover(ctx, &record); err != nil {
		return nil, err
	}
	link, err := c.Connect(ctx, record)
	if err != nil {
		return nil, err
	}
	defer link.Close()
	now, err := c.measure(ctx, link, &record, w)
	if err != nil {
		if old == nil {
			err = errors.Join(err, clearAll(context.WithoutCancel(ctx), link))
		}
		return nil, err
	}
	if err := c.ledger.SetWorker(record); err != nil {
		return nil, err
	}
	added := newWorker(c, record)
	added.load, added.looked, added.pause = now, time.Now(), lookEvery
	return added, nil
}

// measure fills in what the machine has, how fast it is, and what tugg may use there.
func (c *Coordinator) measure(ctx context.Context, link Machine, record *ledger.Worker, asked api.Worker) (load.Load, error) {
	m, err := link.Describe(ctx)
	if err != nil {
		return load.Load{}, err
	}
	for _, other := range c.list() {
		// Two workers on one machine would each remove what the other has placed there.
		if other.Name != record.Name && other.Engine == m.ID {
			return load.Load{}, fmt.Errorf("%s is the same machine as the worker %s", record.Address, other.Name)
		}
	}
	if c.worker(record.Name) == nil {
		// It can have been a worker before, and be removed while it did not answer.
		if err := clearAll(ctx, link); err != nil {
			return load.Load{}, err
		}
	}
	now, err := link.Load(ctx)
	if err != nil {
		return now, err
	}
	record.Engine, record.Architecture, record.HasProcessors, record.HasMemory = m.ID, m.Architecture, m.Processors, m.Memory
	record.Processors, record.Memory = offer(m, now)
	if asked.Processors > 0 {
		record.Processors = asked.Processors
	}
	if asked.Memory > 0 {
		record.Memory = asked.Memory
	}
	if record.Processors > m.Processors || record.Memory > m.Memory {
		return now, fmt.Errorf("containers on %s can have %d processors and %s of memory, not more", record.Name, m.Processors, megabytes(m.Memory))
	}
	if record.Memory < leastMemory {
		return now, fmt.Errorf("only %s of memory are free on %s; --memory says how much tugg may use", megabytes(now.Available), record.Name)
	}
	return now, c.measureSpeed(ctx, link, record)
}

// measureSpeed fills in how fast the machine is, unless this version of the runner has measured
// that already.
func (c *Coordinator) measureSpeed(ctx context.Context, link engine.Engine, record *ledger.Worker) error {
	program, err := c.Runner(record.Architecture)
	if err != nil {
		return err
	}
	by := helper(program)
	if record.MeasuredBy == by {
		return nil
	}
	if err := link.Import(ctx, by, runner.InImage, program); err != nil {
		return err
	}
	conn, err := link.Talk(ctx, engine.Talk{Environment: by, Command: []string{runner.InImage, "speed"}})
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })() // a container that hangs does not end by itself
	text, err := io.ReadAll(conn)
	if err != nil {
		return fmt.Errorf("a container on %s does not work: %w", record.Name, err)
	}
	speed, err := strconv.ParseFloat(strings.TrimSpace(string(text)), 64)
	if err != nil {
		return fmt.Errorf("a container on %s wrote %q instead of its speed", record.Name, text)
	}
	record.Speed, record.MeasuredBy = speed, by
	return nil
}

// closed keeps new steps away from a worker that has none.
func (c *Coordinator) closed(w *worker) error {
	open, err := c.ledger.Active(w.Name)
	if err != nil {
		return err
	}
	if len(open) > 0 || !w.room.close() {
		return fmt.Errorf("%s runs a step; wait for its end or cancel it", w.Name)
	}
	return nil
}

// quit ends whatever still uses the worker.
func (w *worker) quit() {
	w.leave(errGone)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.link != nil {
		w.link.Close()
		w.link = nil
	}
}

// RemoveWorker deletes everything of tugg on a worker and forgets it. One that is lost will not
// answer again, so nothing is deleted there, and its steps count as interrupted.
func (c *Coordinator) RemoveWorker(ctx context.Context, name string, lost bool) error {
	c.changing.Lock()
	defer c.changing.Unlock()
	w := c.worker(name)
	if w == nil {
		return fmt.Errorf("%s is not a worker", name)
	}
	if !lost {
		if err := c.closed(w); err != nil {
			return err
		}
	}
	if err := c.removeWorker(ctx, w, lost); err != nil {
		w.room.open()
		return err
	}
	c.mu.Lock()
	delete(c.workers, name)
	c.mu.Unlock()
	w.quit()
	c.change(true)
	return nil
}

func (c *Coordinator) removeWorker(ctx context.Context, w *worker, lost bool) error {
	link, release, err := w.connected(ctx)
	switch {
	case err == nil && lost:
		release()
		return fmt.Errorf("%s answers; remove it without --lost, so that what tugg has placed there is deleted", w.Name)
	case err == nil:
		err = clearAll(ctx, link)
		release()
		if err != nil {
			w.drop(link)
			return err
		}
	case !lost:
		return fmt.Errorf("%s has to answer, because what tugg has placed there is deleted: %w. If it will never answer again: tugg worker remove %s --lost", w.Name, err, w.Name)
	}
	return c.ledger.RemoveWorker(w.Name)
}

// clearAll deletes everything of tugg on a machine: containers first, because they use the rest.
func clearAll(ctx context.Context, link engine.Engine) error {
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
	return nil
}

// describe says what is known of a worker without asking it.
func (w *worker) describe() api.Worker {
	a := api.Worker{
		Name: w.Name, Address: w.Address, Labels: w.Labels, Architecture: w.Architecture, Speed: w.speed(),
		Processors: w.Processors, Memory: w.Memory, HasProcessors: w.HasProcessors, HasMemory: w.HasMemory, Steps: []api.Step{},
	}
	a.Load, _, _ = w.seen(time.Time{})
	w.state.Lock()
	a.AwaySince, a.Problem = w.away, w.problem
	w.state.Unlock()
	_, running := w.room.use()
	for _, one := range running {
		processors := len(one.share.processors)
		if processors == 0 { // from before a restart
			processors = w.Processors
		}
		a.Steps = append(a.Steps, api.Step{
			Task: one.task.record.ID, Project: one.task.request.Name, Command: one.task.request.Command, Doing: one.doing,
			Since: one.since, Processors: processors, Memory: one.share.memory,
		})
	}
	return a
}

// Workers lists the workers. With now, each is asked what is used at this moment.
func (c *Coordinator) Workers(ctx context.Context, now bool) []api.Worker {
	workers := c.list()
	all := make([]api.Worker, len(workers))
	if !now {
		for i, w := range workers {
			all[i] = w.describe()
		}
		return all
	}
	ctx, cancel := context.WithTimeout(ctx, nowTime)
	defer cancel()
	var asking sync.WaitGroup
	for i, w := range workers {
		asking.Go(func() { all[i] = w.ask(ctx) })
	}
	asking.Wait()
	return all
}

// ask adds to the description of a worker what it answers in time.
func (w *worker) ask(ctx context.Context) api.Worker {
	w.look()
	for w.isLooking() && ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	a := w.describe()
	if !a.AwaySince.IsZero() || len(a.Steps) == 0 || ctx.Err() != nil {
		return a
	}
	link, release, err := w.connected(ctx)
	if err != nil {
		return a
	}
	defer release()
	_, running := w.room.use()
	var measuring sync.WaitGroup
	for i := range a.Steps {
		at := slices.IndexFunc(running, func(one claim) bool {
			return one.task.record.ID == a.Steps[i].Task && one.since.Equal(a.Steps[i].Since)
		})
		if at < 0 || running[at].attempt == 0 {
			continue
		}
		measuring.Go(func() {
			if use, err := link.Measure(ctx, attemptName(running[at].attempt)); err == nil { // it can have ended, or not begun
				a.Steps[i].Now = &api.Use{Processors: use.Processors, Memory: use.Memory}
			}
		})
	}
	measuring.Wait()
	return a
}

func (w *worker) isLooking() bool {
	w.state.Lock()
	defer w.state.Unlock()
	return w.looking
}
