package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/config"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

const (
	leastMemory = 256 << 20 // for a worker to be of use
	nowTime     = 4 * time.Second
	measureFor  = time.Second // to see how busy a step is
)

// Of what a machine has, or containers on it can have, its owner keeps a processor and a quarter of the
// memory. Where the owner's programs use more than that already, tugg gets nine tenths of what
// they leave. macOS always fills its memory, so what is available there at one moment says little.
func offer(m engine.Machine, now load.Load, onMac bool) (processors int, memory int64) {
	memory = m.Memory / 4 * 3
	if now.Available > 0 && !onMac {
		memory = min(memory, now.Available/10*9)
	}
	return max(1, m.Processors-1), memory
}

// Names and labels are words that need no quotes anywhere.
var word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,62}$`)

func checkWord(text string) error {
	if !word.MatchString(text) {
		return fmt.Errorf("%q cannot be the name or a label of a worker; it needs letters, digits, dots and hyphens", text)
	}
	return nil
}

func checkWorker(w api.NewWorker) error {
	if err := checkWord(w.Name); err != nil {
		return err
	}
	if w.Address == "" {
		return errors.New("a worker has an address")
	}
	for _, one := range w.Accounts {
		if !word.MatchString(accountName(one)) {
			return fmt.Errorf("%q is not the address of an account", one)
		}
	}
	return nil
}

// accountName is the first part of an address like tugg@mac.example.com, or nothing.
func accountName(address string) string {
	name, _, ok := strings.Cut(strings.TrimPrefix(address, "ssh://"), "@")
	if !ok {
		return ""
	}
	return name
}

// AddWorker looks at a machine and records it as a worker. One that is a worker already keeps its accounts
// if none are named, and its machines with macOS.
func (c *Coordinator) AddWorker(ctx context.Context, w api.NewWorker) (api.Worker, error) {
	if err := checkWorker(w); err != nil {
		return api.Worker{}, err
	}
	if _, err := c.configure(); err != nil {
		return api.Worker{}, err
	}
	c.changing.Lock()
	defer c.changing.Unlock()
	old := c.worker(w.Name)
	if old != nil {
		if c.at(old) != w.Address {
			return api.Worker{}, fmt.Errorf("%s is the name of the worker at %s; give this one another with --name", w.Name, c.at(old))
		}
		if err := c.closed(old); err != nil {
			return api.Worker{}, err
		}
		has := c.describe(old)
		if len(w.Accounts) == 0 {
			w.Accounts = has.Accounts
		}
		w.Macs = w.Macs || c.worker(macsOf(w.Name)) != nil || old.HasMacs()
	}
	added, err := c.addWorker(ctx, w)
	if err != nil {
		if old != nil {
			old.room.open()
		}
		return api.Worker{}, err
	}
	before := c.together(old)
	c.mu.Lock()
	for _, one := range before {
		delete(c.workers, one.Name)
	}
	c.know(added)
	c.mu.Unlock()
	for _, one := range before {
		one.quit()
	}
	c.change(true)
	return c.describe(added[0]), nil
}

// together are the workers on one machine: the one with this name first, and beside it the accounts, what starts
// machines with macOS, and the virtual machines.
func (c *Coordinator) together(w *worker) []*worker {
	if w == nil {
		return nil
	}
	return append([]*worker{w}, slices.DeleteFunc(c.list(), func(one *worker) bool { return one.Beside != w.Name })...)
}

// shareRooms gives those on a Mac the room of the worker beside which they are.
func (c *Coordinator) shareRooms() {
	for _, w := range c.workers {
		if beside := c.workers[w.Beside]; beside != nil {
			w.share(beside)
		}
	}
}

// share makes a worker take what it needs from the room of the one that has the same machine.
func (w *worker) share(with *worker) {
	if w.room = with.room; w.IsAccount() {
		w.room.accounts++
	}
}

// at is the address that the owner has given for a machine.
func (c *Coordinator) at(w *worker) string { return cmp.Or(w.Host, w.Address) }

// addWorker connects to everything on the machine that runs steps, and records it. The first of
// what it returns stands for the machine.
func (c *Coordinator) addWorker(ctx context.Context, w api.NewWorker) (added []*worker, err error) {
	owner, _, err := c.said()
	if err != nil {
		return nil, err
	}
	said := owner[w.Name]
	var records []ledger.Worker
	first := ledger.Worker{Name: w.Name, Address: w.Address}
	switch err := c.Discover(ctx, &first); {
	case err == nil:
		records = append(records, first)
	case !errors.Is(err, ErrNoContainers):
		return nil, err
	case len(w.Accounts) == 0 && !w.Macs:
		return nil, fmt.Errorf("%w. A Mac with Apple silicon can run steps on itself without one: --macos", err)
	}
	for _, address := range w.Accounts {
		one := ledger.Worker{Name: w.Name, Address: address, Host: w.Address, System: engine.MacOS}
		if len(records) > 0 {
			one.Name, one.Beside = w.Name+"/"+accountName(address), w.Name
		}
		records = append(records, one)
	}
	if w.Macs {
		one := ledger.Worker{Name: w.Name, Address: w.Address, System: engine.MacOSMachine}
		if len(records) > 0 {
			one.Name, one.Beside = macsOf(w.Name), w.Name
		}
		records = append(records, one)
	}
	records[0].Said = said
	// What is not given any more is left clean.
	for _, one := range c.together(c.worker(w.Name)) {
		if one.Number == 0 && !slices.ContainsFunc(records, func(r ledger.Worker) bool { return r.Name == one.Name && r.System == one.System }) {
			if err := c.removeWorker(ctx, one, false); err != nil {
				return nil, err
			}
			c.mu.Lock()
			delete(c.workers, one.Name)
			c.mu.Unlock()
			one.quit()
		}
	}
	var whole int64 // the memory of the machine, if it can start virtual ones
	if !records[0].OnMac() {
		if whole, err = c.hasMemoryForMachines(ctx, records[0]); err != nil {
			return nil, err
		}
	}
	for _, record := range records {
		one, err := c.addOne(ctx, record, given{said, len(records) > 1 || whole > 0}, whole)
		if err != nil {
			return nil, err
		}
		if len(added) > 0 { // the others get what this one has
			one.UsualProcessors = added[0].UsualProcessors
			one.share(added[0])
		}
		added = append(added, one)
	}
	added = append(added, c.machines(added[0], added[0].Virtual)...)
	give(added, said)
	for _, one := range added[:len(records)] { // virtual machines have no record
		if err := c.ledger.SetWorker(one.Worker); err != nil {
			return nil, err
		}
	}
	return added, nil
}

func (c *Coordinator) addOne(ctx context.Context, record ledger.Worker, gets given, whole int64) (*worker, error) {
	link, err := c.Connect(ctx, record)
	if err != nil {
		return nil, err
	}
	defer link.Close()
	now, err := c.measure(ctx, link, &record, gets, whole)
	if err != nil {
		if c.worker(record.Name) == nil {
			err = errors.Join(err, clearAll(context.WithoutCancel(ctx), link, leftovers(record)))
		}
		return nil, err
	}
	added := newWorker(c, record)
	added.load, added.looked, added.pause = now, time.Now(), lookEvery
	return added, nil
}

// measure fills in what the machine has, how fast it is, and what tugg uses there if its owner says nothing.
// whole is the memory of one that can start virtual machines.
func (c *Coordinator) measure(ctx context.Context, link Machine, record *ledger.Worker, gets given, whole int64) (load.Load, error) {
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
		if err := clearAll(ctx, link, leftovers(*record)); err != nil {
			return load.Load{}, err
		}
	}
	if record.HasMacs() && len(m.Images) == 0 {
		return load.Load{}, fmt.Errorf("no macOS for machines is prepared on %s; prepare it with: tugg worker add %s --macos-machine", record.Machine(), record.Address)
	}
	now, err := link.Load(ctx)
	if err != nil {
		return now, err
	}
	record.Engine, record.Architecture, record.HasProcessors, record.HasMemory = m.ID, m.Architecture, m.Processors, m.Memory
	record.Images, record.Note = m.Images, m.Note
	record.UsualProcessors, record.UsualMemory = offer(m, now, record.OnMac())
	most := m.Memory
	if !record.OnMac() {
		record.Virtual, most = whole/4*3, max(most, whole)
	}
	if gets.Processors > m.Processors || gets.memory(*record) > most || whole > 0 && gets.Memory > most {
		return now, tooMuch(record.Name, m.Processors, most)
	}
	if has := gets.memory(*record); record.HasMacs() && has < leastForMac {
		return now, tooSmallForMacs(record.Machine(), has+engine.MacOSMemory, filepath.Join(c.Dir, config.FileName))
	}
	if gets.memory(*record) < leastMemory {
		return now, fmt.Errorf("only %s of memory are free on %s; %s can say how much tugg may use", megabytes(now.Available), record.Name, filepath.Join(c.Dir, config.FileName))
	}
	return now, c.measureSpeed(ctx, link, record)
}

// measureSpeed fills in how fast the machine is, unless this version of the runner has measured
// that already.
func (c *Coordinator) measureSpeed(ctx context.Context, link engine.Engine, record *ledger.Worker) error {
	program, err := c.runnerFor(*record)
	if err != nil {
		return err
	}
	by := helper(program)
	if record.MeasuredBy == by {
		return nil
	}
	text, err := asked(ctx, link, record.Name, program, nil, "speed")
	if err != nil {
		return err
	}
	speed, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil {
		return fmt.Errorf("the runner on %s wrote %q instead of its speed", record.Name, text)
	}
	record.Speed, record.MeasuredBy = speed, by
	return nil
}

// asked has the runner on a worker find something out, and returns what it writes.
func asked(ctx context.Context, link engine.Engine, worker string, program []byte, mounts []engine.Mount, about ...string) (string, error) {
	by := helper(program)
	if err := link.Import(ctx, by, runner.InImage, program); err != nil {
		return "", err
	}
	conn, err := link.Talk(ctx, engine.Talk{Environment: by, Command: append([]string{runner.InImage}, about...), Mounts: mounts})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })() // a container that hangs does not end by itself
	text, err := io.ReadAll(conn)
	if err != nil {
		return "", fmt.Errorf("the runner on %s does not work: %w", worker, err)
	}
	return string(text), nil
}

// closed keeps new steps away from a worker that has none.
func (c *Coordinator) closed(w *worker) error {
	busy := false
	for _, one := range c.together(w) {
		open, err := c.ledger.Active(one.Name)
		if err != nil {
			return err
		}
		busy = busy || len(open) > 0
	}
	if busy || !w.room.close() {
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
	if w == nil || w.Beside != "" {
		return fmt.Errorf("%s is not a worker", name)
	}
	if !lost {
		if err := c.closed(w); err != nil {
			return err
		}
	}
	all := c.together(w)
	if !lost && slices.ContainsFunc(all, func(one *worker) bool { return one.Number > 0 }) {
		if err := c.virtually(ctx, w.Worker, func(v Virtual) error { return v.Remove(ctx) }); err != nil {
			w.room.open()
			return fmt.Errorf("%s has to answer, because the virtual machines there are deleted: %w. If it will never answer again: tugg worker remove %s --lost", w.Name, err, w.Name)
		}
	}
	for _, one := range slices.Backward(all) { // the one that stands for the machine is the last
		if err := c.removeWorker(ctx, one, lost); err != nil {
			w.room.open()
			return err
		}
		c.mu.Lock()
		delete(c.workers, one.Name)
		c.mu.Unlock()
		one.quit()
	}
	c.change(true)
	return nil
}

func (c *Coordinator) removeWorker(ctx context.Context, w *worker, lost bool) error {
	if w.Number > 0 { // it was removed with all others there
		return c.ledger.RemoveWorker(w.Name)
	}
	link, release, err := w.connected(ctx)
	switch {
	case err == nil && lost:
		release()
		return fmt.Errorf("%s answers; remove it without --lost, so that what tugg has placed there is deleted", w.Name)
	case err == nil:
		err = clearAll(ctx, link, everything)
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

// everything are the kinds of what tugg places on a machine, with containers first, because they use the rest.
var everything = []engine.Kind{engine.KindTalk, engine.KindAttempt, engine.KindVolume, engine.KindEnvironment, engine.KindImage}

// leftovers are those that an earlier time as a worker can have left. The macOS for machines is there because it was
// prepared just now.
func leftovers(w ledger.Worker) []engine.Kind {
	if w.HasMacs() {
		return everything[:len(everything)-1]
	}
	return everything
}

// clearAll deletes everything of these kinds on a machine.
func clearAll(ctx context.Context, link engine.Engine, kinds []engine.Kind) error {
	for _, kind := range kinds {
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

// describe says what is known of a machine without asking it.
func (c *Coordinator) describe(w *worker) api.Worker {
	a := api.Worker{
		Name: w.Name, Address: c.at(w), Labels: w.room.given.Load().Labels, Architecture: w.Architecture, Speed: w.speed(),
		Processors: w.processors(), Memory: w.room.all(), HasProcessors: w.HasProcessors, Steps: []api.Step{},
		NoContainers: w.OnMac(),
	}
	a.Load, _, _ = w.seen(time.Time{})
	a.MayKeep = w.mayKeep()
	for _, one := range c.together(w) {
		if one.Number > 0 {
			a.Virtual = a.Virtual || one.virtual()
			continue
		}
		kept, _ := c.ledger.Kept(one.Name) // for people
		a.Kept += sum(kept)
		a.HasMemory = max(a.HasMemory, one.HasMemory)
		one.state.Lock()
		switch {
		case one.IsAccount():
			a.Accounts, a.Images = append(a.Accounts, one.Address), one.images
		case one.HasMacs():
			a.Macs, a.Note = one.images, one.note
		}
		if a.AwaySince.IsZero() && !one.away.IsZero() {
			a.AwaySince, a.Problem = one.away, one.problem
			if one != w {
				a.Problem = "under the account " + one.Address + ": " + one.problem
			}
		}
		one.state.Unlock()
	}
	_, running := w.room.use()
	for _, one := range running {
		processors := len(one.share.processors)
		if processors == 0 { // from before a restart
			processors = w.processors()
		}
		a.Steps = append(a.Steps, api.Step{
			Task: one.task.record.ID, Project: one.task.request.Name, Command: one.task.request.Command, In: one.task.request.Environment.Name, Doing: one.doing,
			Since: one.since, Processors: processors, Memory: one.keeps() + one.wants.own(one.keeps()),
		})
	}
	return a
}

// Workers lists the workers. With now, each is asked what is used at this moment.
func (c *Coordinator) Workers(ctx context.Context, now bool) []api.Worker {
	workers := c.hosts()
	all := make([]api.Worker, len(workers))
	if !now {
		for i, w := range workers {
			all[i] = c.describe(w)
		}
		return all
	}
	ctx, cancel := context.WithTimeout(ctx, nowTime)
	defer cancel()
	var asking sync.WaitGroup
	for i, w := range workers {
		asking.Go(func() { all[i] = c.ask(ctx, w) })
	}
	asking.Wait()
	return all
}

// ask adds to the description of a machine what it answers in time.
func (c *Coordinator) ask(ctx context.Context, w *worker) api.Worker {
	together := c.together(w)
	for _, one := range together {
		one.look()
	}
	for slices.ContainsFunc(together, (*worker).isLooking) && ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	a := c.describe(w)
	_, running := w.room.use()
	var measuring sync.WaitGroup
	for i := range a.Steps {
		at := slices.IndexFunc(running, func(one claim) bool {
			return one.task.record.ID == a.Steps[i].Task && one.since.Equal(a.Steps[i].Since)
		})
		if at < 0 || running[at].attempt == 0 || running[at].wants == nil {
			continue
		}
		measuring.Go(func() {
			on, attempt := running[at].wants, running[at].attempt
			if _, known, _ := on.seen(time.Time{}); !known {
				return
			}
			before, err := on.measure(ctx, attempt)
			if err != nil { // it can have ended, or not begun
				return
			}
			began := time.Now()
			select {
			case <-time.After(measureFor):
			case <-ctx.Done():
				return
			}
			if after, err := on.measure(ctx, attempt); err == nil {
				processors := max(0, (after.Processor-before.Processor).Seconds()/time.Since(began).Seconds())
				a.Steps[i].Now = &api.Use{Processors: processors, Memory: max(after.Memory, after.taken+on.own(after.Memory))}
			}
		})
	}
	measuring.Wait()
	return a
}

// A use is what an attempt uses. taken is what its virtual machine has taken for it from the worker, and does not
// give back before its end.
type use struct {
	engine.Use
	taken int64
}

// measure says what an attempt uses at this moment.
func (w *worker) measure(ctx context.Context, attempt int64) (u use, err error) {
	link, release, err := w.watched(ctx)
	if err != nil {
		return u, err
	}
	defer release()
	if u.Use, err = link.Measure(ctx, attemptName(attempt)); w.HasMacs() {
		u.taken = u.Memory // and its macOS has the rest
	}
	if err != nil || link.virtual == nil {
		return u, err
	}
	taken, err := link.virtual.Use(ctx, w.Number)
	u.taken = max(0, taken-w.beside())
	return u, err
}

// limit gives an attempt that has begun another limit. The record of it is never less than what the
// engine has, whatever happens in between.
func (w *worker) limit(ctx context.Context, attempt int64, memory engine.Memory, more bool) error {
	record := func() error { return w.c.ledger.LimitAttempt(attempt, memory.Limit) }
	if more {
		if err := record(); err != nil {
			return err
		}
	}
	link, release, err := w.watched(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := link.Limit(ctx, attemptName(attempt), memory); err != nil || more {
		return err
	}
	return record()
}

func (w *worker) isLooking() bool {
	w.state.Lock()
	defer w.state.Unlock()
	return w.looking
}
