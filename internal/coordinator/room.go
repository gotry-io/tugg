package coordinator

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/ledger"
)

// A room is what a worker's owner gives to tugg. Steps get parts of it, in the order in which
// they asked.
type room struct {
	mu         sync.Mutex
	memory     int64 // free
	allMemory  int64
	processors []bool   // taken
	coming     []*claim // have chosen this worker, and see to their environment first
	queue      []*claim
	running    []*claim
	shut       bool // nobody can choose this worker
	accounts   int  // of a Mac, for steps on its own system
}

// What is set aside for a step that never ran: enough for most, and so little that several of them
// run side by side. It also gets the processors that nobody else has.
const (
	usualMemory     = 2 << 30
	usualProcessors = 1
)

// A need is what a step asks for. Zero memory stands for all of it: the step has run out of what it
// had, and nobody knows how much it uses.
type need struct {
	memory     int64
	processors int // zero stands for all
}

// A share is what a step got. The processors are set aside for it. The spare ones were free when
// it started, and it may use them too, until a later step gets them and both do.
type share struct {
	memory     int64
	processors []int
	spare      []int
}

// A claim is a step that wants a part of a worker, or has it.
type claim struct {
	need
	most    int // processors that it may use, zero for no limit
	task    *task
	doing   string        // which part of the task it is, for people
	takes   time.Duration // as far as anyone can tell
	wants   *worker       // the one it has chosen, or would choose at the moment
	granted chan struct{}
	share   share
	since   time.Time // when it got its share
	attempt int64
}

// left says how much longer a step runs, as far as anyone can tell.
func (c *claim) left() time.Duration {
	return max(c.takes-time.Since(c.since), c.takes/10, time.Second)
}

func newRoom(memory int64, processors int) *room {
	return &room{memory: memory, allMemory: memory, processors: make([]bool, processors)}
}

func (r *room) free() int {
	n := 0
	for _, taken := range r.processors {
		if !taken {
			n++
		}
	}
	return n
}

// size is what a need comes to here. Nobody gets more than there is.
func (r *room) size(n need) (memory int64, processors int) {
	memory, processors = n.memory, n.processors
	if memory == 0 || memory > r.allMemory {
		memory = r.allMemory
	}
	if processors == 0 || processors > len(r.processors) {
		processors = len(r.processors)
	}
	return memory, processors
}

// serve gives the first in the queue what it needs, as long as that is there. Must be called
// with mu held.
func (r *room) serve() {
	for len(r.queue) > 0 {
		c := r.queue[0]
		memory, processors := r.size(c.need)
		if len(r.running) >= maxSteps || memory > r.memory || processors > r.free() {
			return
		}
		c.share.memory = memory
		for i := range r.processors {
			switch {
			case r.processors[i]:
			case len(c.share.processors) < processors:
				r.processors[i] = true
				c.share.processors = append(c.share.processors, i)
			case c.most == 0 || processors+len(c.share.spare) < c.most:
				c.share.spare = append(c.share.spare, i)
			}
		}
		r.memory -= memory
		c.since = time.Now()
		r.running = append(r.running, c)
		r.queue = r.queue[1:]
		close(c.granted)
	}
}

// claim waits for room. waiting is called if there is none at once.
func (r *room) claim(ctx context.Context, c *claim, n need, takes time.Duration, waiting func()) error {
	r.mu.Lock()
	c.need, c.takes, c.share, c.granted = n, takes, share{}, make(chan struct{})
	r.coming = without(r.coming, c)
	r.queue = append(r.queue, c)
	r.serve()
	r.mu.Unlock()
	select {
	case <-c.granted:
	default:
		waiting()
	}
	select {
	case <-c.granted:
		return nil
	case <-ctx.Done():
		r.release(c)
		return context.Cause(ctx)
	}
}

// occupy counts a step that runs already, from before a restart. Which processors it has is not
// recorded, so it takes none away from others.
func (r *room) occupy(c *claim, memory int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.share.memory, c.since = memory, time.Now()
	r.memory -= memory
	r.coming = without(r.coming, c)
	r.running = append(r.running, c)
}

// release gives back what a claim has, or takes it out of the queue. A second time has no effect.
func (r *room) release(c *claim) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Contains(r.running, c) {
		r.memory += c.share.memory
		for _, p := range c.share.processors {
			r.processors[p] = false
		}
	}
	r.coming, r.queue, r.running = without(r.coming, c), without(r.queue, c), without(r.running, c)
	r.serve()
}

// expect keeps room for a claim that comes later, after its environment was made. It says
// whether the worker still takes steps.
func (r *room) expect(c *claim) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.shut {
		r.coming = append(r.coming, c)
	}
	return !r.shut
}

// close keeps new steps away, if there are none now.
func (r *room) close() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.coming)+len(r.queue)+len(r.running) > 0 || r.shut {
		return false
	}
	r.shut = true
	return true
}

func (r *room) open() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shut = false
}

// mark notes under which number a claim runs.
func (r *room) mark(c *claim, attempt int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.attempt = attempt
}

func without(all []*claim, c *claim) []*claim {
	return slices.DeleteFunc(all, func(one *claim) bool { return one == c })
}

// when says how long it takes until there is room for a step, behind those that came before it.
// Zero means that there is room now.
func (r *room) when(n need, ahead []*claim) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	ahead = slices.Concat(r.coming, r.queue, ahead)
	memory, processors := r.size(n)
	var before time.Duration
	for _, c := range ahead {
		m, p := r.size(c.need)
		memory, processors, before = memory+m, processors+p, before+c.takes
	}
	freeMemory, freeProcessors := r.memory, r.free()
	if len(r.running)+len(ahead) < maxSteps && memory <= freeMemory && processors <= freeProcessors {
		return 0
	}
	running := slices.Clone(r.running)
	slices.SortFunc(running, func(a, b *claim) int { return int(a.left() - b.left()) })
	var last time.Duration
	for _, c := range running {
		last = c.left()
		freeMemory, freeProcessors = freeMemory+c.share.memory, freeProcessors+len(c.share.processors)
		if memory <= freeMemory && processors <= freeProcessors {
			return last
		}
	}
	return max(last+before, time.Second) // not all of them at once, so those before it end first
}

// freeAccounts is how many accounts of a Mac no step has, or has chosen.
func (r *room) freeAccounts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := map[*worker]bool{}
	for _, c := range slices.Concat(r.coming, r.queue, r.running) {
		if c.wants != nil && c.wants.OnMac() {
			taken[c.wants] = true
		}
	}
	return max(0, r.accounts-len(taken))
}

// first returns those of the claims that came earlier which get their part of this room first. A
// step for the Mac itself needs an account as well. While there is none for it, it keeps nobody
// from the memory. free is how many accounts are left after them.
func (r *room) first(before []*claim) (ahead []*claim, free int) {
	free = r.freeAccounts()
	for _, b := range before {
		if b.wants == nil || b.wants.room != r {
			continue
		}
		if b.wants.OnMac() {
			if free == 0 {
				continue
			}
			free--
		}
		ahead = append(ahead, b)
	}
	return ahead, free
}

// turn says how long it takes until a Mac's account is free, which runs one step at a time.
func (r *room) turn(w *worker, ahead []*claim) (wait time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range slices.Concat(ahead, r.coming, r.queue) {
		if c.wants == w {
			wait += max(c.takes, time.Second)
		}
	}
	for _, c := range r.running {
		if c.wants == w {
			wait += c.left()
		}
	}
	return wait
}

// use says how much memory is free, and what runs, the oldest first.
func (r *room) use() (free int64, running []claim) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.running {
		running = append(running, *c)
	}
	return r.memory, running
}

// expect says what a step needs, from what its last runs used, the newest first.
func expect(runs []ledger.Attempt, declaredMemory int64, declaredCPUs int) need {
	n := need{memory: declaredMemory, processors: declaredCPUs}
	var held, peak int64
	var busy float64
	network := false
	for _, a := range runs {
		u := a.Ending.Usage
		held, peak, busy = max(held, u.Held), max(peak, u.Peak), max(busy, u.Processors)
		network = network || a.Ending.Network.Used()
	}
	if len(runs) == 0 {
		return need{memory: cmp.Or(n.memory, usualMemory), processors: cmp.Or(n.processors, usualProcessors)}
	}
	if n.memory == 0 && peak > 0 && runs[0].Ending.Memory == 0 {
		// The highest use counts files that the kernel keeps in memory and could give up. The
		// other number does not, but may have missed a short moment. A step that used the
		// network is not run again when it runs out, so it gets the larger amount.
		const spare = 256 << 20
		n.memory = max(min(held*6/5+spare, peak*6/5), spare)
		if network {
			n.memory = max(peak*6/5, spare)
		}
	}
	if used := max(1, int(math.Ceil(busy))); n.processors == 0 || used < n.processors {
		n.processors = used
	}
	return n
}

// on is the need on a worker. If the step has not run there, its caches are empty, and filling them
// can take more memory than using them.
func (n need) on(ranHere bool, declaredMemory int64) need {
	if !ranHere && declaredMemory == 0 && n.memory > 0 {
		n.memory = max(n.memory, usualMemory)
	}
	return n
}

func megabytes(n int64) string {
	if n >= 10<<30 || n >= 1<<30 && n%(1<<30) == 0 {
		return fmt.Sprintf("%d GB", n>>30)
	}
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}
