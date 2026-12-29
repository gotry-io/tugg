package coordinator

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/step"
	"github.com/gotry-io/tugg/internal/virtual"
)

// A Virtual is a connection to a machine that can perhaps start virtual ones. Steps that start
// containers run in them, one in each (docs/design/virtual-machines.md).
type Virtual interface {
	// Memory is what the machine has, or zero if it cannot start any.
	Memory(ctx context.Context) (int64, error)

	// Missing says what has to be brought before the first one starts, with Put and Fetch.
	Missing(ctx context.Context) ([]string, error)
	Put(ctx context.Context, disk io.Reader) error
	Fetch(ctx context.Context) error

	// Start starts the machine with this number, unless it runs, and connects to the engine inside. From
	// then on, this connection ends with that one, and the machine belongs to this turn, a word that nobody
	// else uses. The error is virtual.ErrLacking if something is missing.
	Start(ctx context.Context, number int, turn string, processors int, memory int64) (Machine, error)

	// End ends the machine, with whatever runs in it, unless it has been started for another turn. One of a
	// coordinator that was killed can arrive when the next one has a step there.
	End(ctx context.Context, number int, turn string) error

	Use(ctx context.Context, number int) (int64, error)  // of memory that a machine has taken
	Running(ctx context.Context) (map[int]string, error) // the numbers, and whose turn it is
	Sizes(ctx context.Context) (map[int]int64, error)    // of the disks of all machines that there are
	Delete(ctx context.Context, number int) error        // a machine that does not run, with its disk
	Remove(ctx context.Context) error                    // all of them, and what was brought
	Close() error
}

const (
	// ownMemory is what a virtual machine takes for Linux and its Docker, beside its step.
	ownMemory = 512 << 20
	// spareMemory is what it could take beyond that. A machine without any would end what runs in it.
	spareMemory = 512 << 20
	// lentMemory is the most that a step in one is lent. It takes memory for files, too, and does not
	// give it back before its end.
	lentMemory = 2 << 30

	leastForMachines = 3 * ownMemory // for a machine to be of use
	virtualTime      = 90 * time.Second
)

// machines are the virtual machines that a worker can start, of which each is a worker of its own here,
// because it has its own files and environments, and runs one step at a time. As long as no step has chosen
// one, it is nothing but a name.
func (c *Coordinator) machines(host *worker, memory int64) (all []*worker) {
	if memory == 0 {
		return nil
	}
	for n := 1; n <= maxSteps; n++ {
		record := host.Worker
		record.Name, record.Beside, record.Number = machineName(host.Name, n), host.Name, n
		record.Engine, record.Virtual = "", memory
		one := newWorker(c, record)
		one.host, one.room = host, host.room
		all = append(all, one)
	}
	return all
}

func machineName(host string, number int) string { return fmt.Sprintf("%s#%02d", host, number) }

// virtual says whether a worker is a virtual machine to which its owner gives enough.
func (w *worker) virtual() bool { return w.Number > 0 && w.memory()+ownMemory >= leastForMachines }

// beside is the memory that a machine takes on a worker beside its step.
func (w *worker) beside() int64 {
	switch {
	case w.Number > 0:
		return ownMemory
	case w.HasMacs():
		return engine.MacOSMemory
	}
	return 0
}

// own is what it takes beside a step that has so much.
func (w *worker) own(memory int64) int64 {
	if w.HasMacs() {
		return max(w.beside(), engine.LeastMacOSMemory-memory)
	}
	return w.beside()
}

// atOnce is how many steps a worker can run at most.
func (w *worker) atOnce() int {
	switch {
	case w.IsAccount() || w.Number > 0:
		return 1
	case w.HasMacs():
		return macsAtOnce
	}
	return maxSteps
}

// virtually does something with the connection for a worker's virtual machines, and closes it.
func (c *Coordinator) virtually(ctx context.Context, w ledger.Worker, do func(Virtual) error) error {
	if c.Virtual == nil {
		return errors.New("this coordinator starts no virtual machines")
	}
	v, err := c.Virtual(ctx, w)
	if err != nil {
		return err
	}
	return errors.Join(do(v), v.Close())
}

// hasMemoryForMachines is the memory of a machine that can start virtual ones, and otherwise zero.
func (c *Coordinator) hasMemoryForMachines(ctx context.Context, w ledger.Worker) (memory int64, err error) {
	if c.Virtual == nil {
		return 0, nil
	}
	err = c.virtually(ctx, w, func(v Virtual) (err error) { memory, err = v.Memory(ctx); return err })
	return memory, err
}

// open connects to the worker. A virtual machine is started for that.
func (w *worker) open(ctx context.Context) (*link, error) {
	if w.Number == 0 {
		m, err := w.c.Connect(ctx, w.Worker)
		if err != nil {
			return nil, err
		}
		return &link{Machine: m}, nil
	}
	v, err := w.c.Virtual(ctx, w.Worker)
	if err != nil {
		return nil, err
	}
	w.turn = strings.ToLower(rand.Text())
	m, err := v.Start(ctx, w.Number, w.turn, w.processors(), w.memory()+ownMemory+spareMemory)
	if err != nil {
		return nil, errors.Join(err, v.Close())
	}
	return &link{Machine: m, virtual: v}, nil
}

// rest ends a virtual machine whose step is over, so that others can have its memory. Whoever calls it still
// has the claim for the machine. When the coordinator stops, steps go on.
func (w *worker) rest() {
	if w.Number == 0 || w.c.ctx.Err() != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.turn == "" {
		return
	}
	ctx, cancel := context.WithTimeout(w.c.ctx, cleaningTime)
	defer cancel()
	var err error
	if w.link != nil {
		err = w.link.virtual.End(ctx, w.Number, w.turn)
		w.link.Close()
		w.link = nil
	} else { // nobody has used it for a while, or it did not answer
		err = w.c.virtually(ctx, w.Worker, func(v Virtual) error { return v.End(ctx, w.Number, w.turn) })
	}
	if err != nil {
		w.host.forgotten(true)
		return
	}
	w.turn = ""
}

// forgotten notes whether a virtual machine may run that nobody needs.
func (w *worker) forgotten(it bool) {
	w.state.Lock()
	defer w.state.Unlock()
	w.stray = it
}

// endStrays ends virtual machines that no step has. One can run because its worker did not answer when it was
// to be ended, or because the coordinator was killed.
func (w *worker) endStrays() {
	all := slices.DeleteFunc(w.c.together(w), func(one *worker) bool { return one.Number == 0 })
	w.state.Lock()
	stray := w.stray && len(all) > 0
	w.stray = false
	w.state.Unlock()
	if !stray {
		return
	}
	w.c.all.Go(func() {
		ctx, done := w.within(w.c.ctx)
		defer done()
		ctx, cancel := context.WithTimeout(ctx, answerTime)
		defer cancel()
		if err := w.c.virtually(ctx, w.Worker, func(v Virtual) error {
			running, err := v.Running(ctx)
			for _, one := range all {
				if turn, on := running[one.Number]; on {
					err = errors.Join(err, one.endStray(ctx, v, turn))
				}
			}
			return err
		}); err != nil {
			w.forgotten(true)
		}
	})
}

func (w *worker) endStray(ctx context.Context, v Virtual, turn string) error {
	w.mu.Lock() // a step that chooses it now starts it after this
	defer w.mu.Unlock()
	if w.room.chosen(w) {
		return nil // and that step ends it
	}
	if active, err := w.c.ledger.Active(w.Name); err != nil || len(active) > 0 {
		return err
	}
	return v.End(ctx, w.Number, turn)
}

// start makes sure that the virtual machine a step has chosen runs.
func (t *task) start(w *worker, mine *claim) error {
	for try := 1; ; try++ {
		err := w.do(t.ctx, t.say, func(context.Context, engine.Engine) error { return nil })
		if errors.Is(err, virtual.ErrLacking) && try <= tries {
			w.room.pause(mine) // it does not run, so nothing from before a restart has memory there
			err = t.equip(w.host)
			if err == nil {
				continue
			}
		}
		if errors.Is(err, virtual.ErrFailed) || errors.Is(err, virtual.ErrLacking) {
			return unfitting{fmt.Errorf("no virtual machine starts on %s: %w", w.Machine(), err)}
		}
		return err
	}
}

// equip brings a machine what it needs to start virtual ones. The disk for them is made there, in a container.
func (t *task) equip(host *worker) error {
	done, err := t.c.makingOnly(t.ctx, host.Name+" virtual machines")
	if err != nil {
		return err
	}
	defer done()
	with := func(do func(Virtual) error) error {
		for try := 1; ; try++ {
			// It waits here as long as the machine does not answer.
			if err := host.do(t.ctx, t.say, func(context.Context, engine.Engine) error { return nil }); err != nil {
				return err
			}
			err := t.c.virtually(t.ctx, host.Worker, do)
			if err == nil || t.ctx.Err() != nil || try == tries {
				return err
			}
			select {
			case <-time.After(shortestWait << try):
			case <-t.ctx.Done():
				return t.cause()
			}
		}
	}
	var missing []string
	if err := with(func(v Virtual) (err error) { missing, err = v.Missing(t.ctx); return err }); err != nil {
		return err
	}
	if slices.Contains(missing, virtual.MissingDisk) {
		disk, err := t.disk(host)
		if err != nil {
			return err
		}
		if err := with(func(v Virtual) error {
			from, err := t.open(disk)
			if err != nil {
				return err
			}
			defer from.Close()
			return v.Put(t.ctx, from)
		}); err != nil {
			return err
		}
	}
	if slices.Contains(missing, virtual.MissingProgram) {
		t.say("Fetching the program that starts virtual machines on %s. This is needed once.", host.Machine())
		return with(func(v Virtual) error { return v.Fetch(t.ctx) })
	}
	return nil
}

// disk makes the disk for virtual machines.
func (t *task) disk(host *worker) (runner.File, error) {
	t.say("Making the disk for virtual machines on %s. This is needed once.", host.Machine())
	image, err := t.image(host, virtual.Image)
	if err != nil {
		return runner.File{}, err
	}
	p := plan{
		name: "the disk for virtual machines on " + host.Name, worker: host, step: virtual.Disk(), repeatable: true,
		claim:  &claim{task: t, doing: "making the disk for virtual machines", wants: host},
		mounts: []engine.Mount{{Volume: storeVolume + short(t.request.Project), Path: runner.Inside.Store, ReadOnly: true}},
	}
	p.source.Image, p.step.User = image.Pinned, image.User
	p.ID = step.Of(step.Base(image.Pinned, host.Architecture), p.step)
	ending, err := t.finish(p)
	host.room.release(p.claim)
	if err != nil {
		return runner.File{}, err
	}
	if !ending.Succeeded() || len(ending.Outputs) != 1 {
		var record api.Task
		t.judge(&record, ending)
		return runner.File{}, unfitting{fmt.Errorf("the disk for virtual machines cannot be made on %s: %s", host.Machine(), record.Reason)}
	}
	return ending.Outputs[0], nil
}

// withoutMachines says why no worker runs steps that start containers.
func withoutMachines(hosts []*worker) error {
	var names []string
	for _, w := range hosts {
		if names = append(names, w.Name); !w.isMeasured() {
			names[len(names)-1] += ", which does not answer"
		}
	}
	return unable{fmt.Errorf("its commands start containers, and no worker offers that (%s). It takes a Mac with Apple silicon that runs containers already; add one with: tugg worker add", strings.Join(names, "; "))}
}
