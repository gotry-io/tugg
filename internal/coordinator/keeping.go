package coordinator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

// What tugg keeps, and what goes first, is in docs/design/keeping.md.
const (
	mostKept  = 100 << 30 // on a worker, unless its owner says something else
	mostOwn   = 10 << 30  // on the coordinator's computer
	mostFree  = 20 << 30  // that a disk needs, however large it is
	unusedFor = 30 * 24 * time.Hour
	snapshots = 24 * time.Hour // for which a Mac has what was deleted

	tidyEvery  = time.Hour
	hurryEvery = 10 * time.Minute // when a disk is nearly full
	tidyTime   = 15 * time.Minute
	justUsed   = 2 * time.Hour // files can belong to a task that is about to come

	// kindDisk is the disk of a virtual machine, with everything in it. Its ID is the number of the machine.
	kindDisk engine.Kind = "disk"
)

// A disk is the one on which a machine keeps what is tugg's.
type disk struct {
	free, all int64 // zero if they are not known
	mac       bool  // the Mac itself has said it
	holds     bool  // what is deleted takes its space for a while
}

// needs is how much of a disk has to be free.
func (d disk) needs() int64 { return min(d.all/10, mostFree) }

func (c *Coordinator) machineOf(w *worker) *worker { return c.worker(w.Machine()) }

// sawDisk notes what a Mac says about its disk.
func (c *Coordinator) sawDisk(w *worker, now load.Load) {
	if host := c.machineOf(w); host != nil && now.Disk > 0 {
		host.state.Lock()
		defer host.state.Unlock()
		host.disk = disk{now.Free, now.Disk, true, now.Snapshots}
	}
}

// reachedDisk notes what the runner says about the disk where it stores files. On a Mac, that can be the one of a
// virtual machine, and what the Mac says counts.
func (c *Coordinator) reachedDisk(w *worker, free, all int64) {
	if host := c.machineOf(w); host != nil {
		host.state.Lock()
		defer host.state.Unlock()
		if !host.disk.mac {
			host.disk = disk{free: free, all: all}
		}
	}
}

// mayKeep is how much tugg may keep on a machine.
func (w *worker) mayKeep() int64 {
	if said := w.room.given.Load().Disk; said > 0 {
		return said
	}
	w.state.Lock()
	defer w.state.Unlock()
	if w.disk.all == 0 {
		return mostKept
	}
	return min(w.disk.all/5, mostKept)
}

// lacks is how much more has to be free on the disk of a machine.
func (c *Coordinator) lacks(host *worker) int64 {
	host.state.Lock()
	d := host.disk
	host.state.Unlock()
	return c.lacksOn(host.Name, d)
}

func (c *Coordinator) lacksOn(name string, d disk) int64 {
	lacks := d.needs() - d.free
	if lacks > 0 && d.holds {
		freed, _ := c.ledger.Freed(name, time.Now().Add(-snapshots))
		lacks -= freed
	}
	return lacks
}

// use notes what the task needs on a worker, before it looks for it there, in the order in which it was made. From
// then on nothing of that is deleted until the task has left the worker.
func (t *task) use(w *worker, items ...engine.Item) error {
	w.keeping.Lock()
	defer w.keeping.Unlock()
	t.mu.Lock()
	if t.uses == nil {
		t.uses = map[string][]engine.Item{}
	}
	t.uses[w.Name] = append(t.uses[w.Name], items...)
	t.mu.Unlock()
	return t.c.ledger.Use(w.Name, slices.DeleteFunc(slices.Clone(items), func(one engine.Item) bool { return one.Kind == engine.KindAttempt }))
}

func (t *task) needsOn(w *worker) []engine.Item {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.uses[w.Name])
}

// needed is what steps need on a worker, also what is still being made for them. A step from before a restart says
// that when its task comes to it. Until then it is not known.
func (w *worker) needed() (all []engine.Item, known bool, err error) {
	for _, t := range w.room.tasks() {
		all = append(all, t.needsOn(w)...)
	}
	active, err := w.c.ledger.Active(w.Name)
	return all, err == nil && !slices.ContainsFunc(active, func(a ledger.Attempt) bool {
		t := w.c.task(a.Task)
		return t == nil || !slices.Contains(t.needsOn(w), engine.Item{Kind: engine.KindAttempt, ID: attemptName(a.ID)})
	}), err
}

// isUsed says whether a step needs something on a worker, or whether that is not known.
func (w *worker) isUsed(item engine.Item) (bool, error) {
	all, known, err := w.needed()
	return !known || slices.Contains(all, item), err
}

// neededNow is what has to stay known if it is not found on the worker from that time on.
func (w *worker) neededNow() (all []engine.Item, at time.Time, err error) {
	w.keeping.Lock()
	defer w.keeping.Unlock()
	all, known, err := w.needed()
	if err == nil && !known {
		var kept []ledger.Kept
		kept, err = w.c.ledger.Kept(w.Name)
		for _, one := range kept {
			all = append(all, one.Item)
		}
	}
	return all, time.Now().Add(-time.Second), err // Use sets some of the times back a little
}

// isDue says whether a machine is to be tidied now. If it is, the next time comes later.
func (w *worker) isDue(hurry bool) bool {
	w.state.Lock()
	defer w.state.Unlock()
	if since := time.Since(w.tidied); since < hurryEvery || !hurry && since < tidyEvery {
		return false
	}
	w.tidied = time.Now()
	return true
}

// makeRoom has a machine give up what is too much, from time to time, while a step of the task is there. The step
// waits for that only if the disk is nearly full, and not for long. If it fails, the next time comes.
func (t *task) makeRoom(w *worker) {
	host := t.c.machineOf(w)
	if host == nil {
		return
	}
	hurry := t.c.lacks(host) > 0
	if !host.isDue(hurry) {
		return
	}
	done := make(chan struct{})
	t.c.all.Go(func() {
		defer close(done)
		_ = t.c.tidy(t.c.ctx, host)
	})
	if !hurry {
		return
	}
	t.say("The disk of %s is nearly full. Looking for what can be deleted there.", host.Machine())
	select {
	case <-done:
	case <-time.After(t.c.hurry):
	case <-t.ctx.Done():
	}
}

// makeRoomAfter does the same when a step has left the machine, if there was too much that it had used.
func (c *Coordinator) makeRoomAfter(w *worker) {
	host := c.machineOf(w)
	if host == nil {
		return
	}
	host.state.Lock()
	over := host.over
	host.state.Unlock()
	if over && c.ctx.Err() == nil && host.isDue(true) {
		c.all.Go(func() { _ = c.tidy(c.ctx, host) })
	}
}

// tidy deletes what nobody has used for long, and what is more than a machine may keep.
func (c *Coordinator) tidy(ctx context.Context, host *worker) error {
	if !host.tidying.TryLock() {
		return nil
	}
	defer host.tidying.Unlock()
	ctx, done := host.within(ctx)
	defer done()
	ctx, cancel := context.WithTimeout(ctx, tidyTime)
	defer cancel()
	kept, total, problem := c.weigh(ctx, host)
	slices.SortFunc(kept, func(a, b ledger.Kept) int { return a.Used.Compare(b.Used) })
	excess, lacks := total-host.mayKeep(), c.lacks(host)
	for _, one := range kept {
		if excess <= 0 && lacks <= 0 && time.Since(one.Used) < unusedFor || ctx.Err() != nil {
			break
		}
		gone, err := c.giveUp(ctx, host, one)
		problem = errors.Join(problem, err)
		if gone {
			excess -= one.Size
			lacks -= one.Size
		}
	}
	host.state.Lock()
	host.over = excess > 0 || lacks > 0
	host.state.Unlock()
	return problem
}

// weigh brings the records of what a machine has up to date. It returns what can be deleted, and how much there is
// in all. A virtual machine that runs has a disk, and in it something that can be deleted.
func (c *Coordinator) weigh(ctx context.Context, host *worker) (kept []ledger.Kept, total int64, problem error) {
	for _, w := range c.together(host) {
		needed, at, err := w.neededNow()
		var items []engine.Item
		if err == nil {
			items, err = c.weighed(ctx, w)
		}
		if errors.Is(err, errOff) {
			continue // its disk stands for everything in it
		}
		if err == nil {
			err = c.ledger.Weighed(w.Name, items, needed, at)
		}
		known, unknown := c.ledger.Kept(w.Name)
		if w.Number == 0 {
			total += sum(known)
		}
		if err == nil {
			kept = append(kept, known...)
		}
		problem = errors.Join(problem, err, unknown)
	}
	return kept, total, problem
}

func sum(kept []ledger.Kept) (size int64) {
	for _, one := range kept {
		size += one.Size
	}
	return size
}

func (c *Coordinator) weighed(ctx context.Context, w *worker) ([]engine.Item, error) {
	link, release, err := w.watched(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	found, err := link.Weigh(ctx)
	if err != nil {
		return nil, err
	}
	sizes := map[engine.Item]int64{} // an environment can be there twice, once without its name
	var volumes []string
	for _, one := range found {
		switch {
		case one.Kind == engine.KindVolume && attemptNames.MatchString(one.ID):
		case one.Size == engine.Unweighed:
			volumes = append(volumes, one.ID)
		default:
			sizes[engine.Item{Kind: one.Kind, ID: one.ID}] += one.Size
		}
	}
	if err := c.weighVolumes(ctx, w, link, volumes, sizes); err != nil {
		return nil, err
	}
	if slices.ContainsFunc(c.list(), func(one *worker) bool { return one.Beside == w.Name && one.Number > 0 }) {
		if err := c.virtually(ctx, w.Worker, func(v Virtual) error {
			disks, err := v.Sizes(ctx)
			for number, size := range disks {
				sizes[engine.Item{Kind: kindDisk, ID: strconv.Itoa(number)}] = size
			}
			return err
		}); err != nil {
			return nil, err
		}
	}
	var items []engine.Item
	for one, size := range sizes {
		one.Size = size
		items = append(items, one)
	}
	return items, nil
}

// weighVolumes has the runner add up what is in volumes. Only tidy deletes them, so they stay for that long.
func (c *Coordinator) weighVolumes(ctx context.Context, w *worker, link engine.Engine, volumes []string, sizes map[engine.Item]int64) error {
	if len(volumes) == 0 {
		return nil
	}
	program, err := c.runnerFor(w.Worker)
	if err != nil {
		return err
	}
	about := []string{"weigh"}
	var mounts []engine.Mount
	for i, volume := range volumes {
		mounts = append(mounts, engine.Mount{Volume: volume, Path: fmt.Sprintf("/volumes/%d", i), ReadOnly: true})
		about = append(about, mounts[i].Path)
	}
	text, err := asked(ctx, link, w.Name, program, mounts, about...)
	if err != nil {
		return err
	}
	lines := strings.Fields(text)
	if len(lines) != len(volumes) {
		return fmt.Errorf("the runner on %s wrote %q about %d volumes", w.Name, text, len(volumes))
	}
	for i, volume := range volumes {
		if sizes[engine.Item{Kind: engine.KindVolume, ID: volume}], err = strconv.ParseInt(lines[i], 10, 64); err != nil {
			return fmt.Errorf("the runner on %s: %w", w.Name, err)
		}
	}
	return nil
}

// giveUp deletes something, unless a step uses it. A task that is about to use it waits, and then finds that it is
// missing.
func (c *Coordinator) giveUp(ctx context.Context, host *worker, one ledger.Kept) (bool, error) {
	w := c.worker(one.Worker)
	if w == nil {
		return false, nil
	}
	w.keeping.Lock()
	defer w.keeping.Unlock()
	item := engine.Item{Kind: one.Kind, ID: one.ID}
	used, err := w.isUsed(item)
	if used || err != nil {
		return false, err
	}
	if one.Kind == kindDisk {
		number, wrong := strconv.Atoi(one.ID)
		if wrong != nil {
			return false, wrong
		}
		inside := c.worker(machineName(host.Name, number))
		if inside != nil && w.room.chosen(inside) { // perhaps for a step from before a restart
			return false, nil
		}
		if err = c.virtually(ctx, host.Worker, func(v Virtual) error { return v.Delete(ctx, number) }); err == nil {
			err = c.ledger.Weighed(machineName(host.Name, number), nil, nil, time.Now()) // nothing
		}
	} else {
		var link *link
		var release func()
		if link, release, err = w.watched(ctx); err == nil {
			err = link.Remove(ctx, item)
			release()
		}
	}
	if err != nil {
		return false, err
	}
	return true, errors.Join(c.ledger.Forget(one), c.ledger.Free(host.Name, one.Size, time.Now().Add(-snapshots)))
}

// ownName is that of the coordinator's computer in the records of what was deleted. No worker has it.
const ownName = ""

// A trimming is what is known of the files, logs and records on the coordinator's computer.
type trimming struct {
	mu   sync.Mutex // held while that goes on
	last time.Time

	state sync.Mutex
	limit int64 // that the owner has said, or zero
	kept  int64 // as far as is known
}

// ownDisk says how much is kept on this computer, and how much may be.
func (c *Coordinator) ownDisk() (kept, may int64) {
	c.own.state.Lock()
	defer c.own.state.Unlock()
	if may = c.own.limit; may == 0 {
		may = mostOwn
	}
	return c.own.kept, may
}

// trim deletes the files, tasks and logs on this computer that are too much, from time to time.
func (c *Coordinator) trim() {
	if !c.own.mu.TryLock() {
		return
	}
	defer c.own.mu.Unlock()
	if time.Since(c.own.last) < tidyEvery {
		return
	}
	c.own.last = time.Now()
	free, all, err := runner.OnDisk(c.Dir)
	if err != nil {
		return
	}
	on := disk{free: free, all: all}
	if on.needs() > free { // which takes a second to find out
		here, _ := load.Here(c.ctx)
		on.holds = here.Snapshots
	}
	_ = c.trimOn(on) // if it fails, the next time comes
}

func (c *Coordinator) trimOn(on disk) error {
	// One can go when it is over, or when it was not used for a moment.
	type thing struct {
		at     time.Time
		size   int64
		delete func() error
	}
	var things []thing
	total, err := c.ledger.Size()
	if err != nil {
		return err
	}
	needed, err := c.neededFiles()
	if err != nil {
		return err
	}
	files, err := c.store.List()
	if err != nil {
		return err
	}
	for _, f := range files {
		total += f.Size
		if !needed[f.Sum] {
			things = append(things, thing{f.Used, f.Size, func() error { return c.store.Delete(f.Sum) }})
		}
	}
	tasks, err := c.ledger.EndedTasks()
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if info, err := os.Stat(c.journalPath(t.ID)); err == nil {
			t.Size += info.Size()
			total += info.Size()
		}
		things = append(things, thing{t.At, t.Size, func() error { return errors.Join(c.ledger.DeleteTask(t.ID), os.RemoveAll(c.journalPath(t.ID))) }})
	}
	slices.SortFunc(things, func(a, b thing) int { return a.at.Compare(b.at) })
	_, limit := c.ownDisk()
	excess, lacks := total-limit, c.lacksOn(ownName, on)
	var problem error
	var freed int64
	for _, one := range things {
		if excess <= 0 && lacks <= 0 || time.Since(one.at) < justUsed || c.ctx.Err() != nil {
			break
		}
		if err := one.delete(); err != nil {
			problem = errors.Join(problem, err)
			continue
		}
		total, excess, lacks, freed = total-one.size, excess-one.size, lacks-one.size, freed+one.size
	}
	if freed > 0 {
		problem = errors.Join(problem, c.ledger.Free(ownName, freed, time.Now().Add(-snapshots)))
	}
	c.own.state.Lock()
	c.own.kept = total
	c.own.state.Unlock()
	return problem
}

// neededFiles are those of tasks that have not ended.
func (c *Coordinator) neededFiles() (map[string]bool, error) {
	open, err := c.ledger.Open()
	needed := map[string]bool{}
	for _, one := range open {
		r, unknown := c.ledger.Request(one.ID)
		err = errors.Join(err, unknown)
		files := slices.Clone(r.Step.Files)
		for _, in := range r.Environment.Install {
			files = append(files, in.Files...)
		}
		for _, f := range files {
			needed[f.Sum] = true
		}
	}
	return needed, err
}
