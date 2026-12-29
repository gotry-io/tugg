package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
)

// A room is what a worker's owner gives to tugg. Steps get parts of it, in the order in which
// they asked. On a Mac, its containers and its accounts are workers that share one room.
type room struct {
	given      atomic.Pointer[given] // never nil
	mu         sync.Mutex
	memory     int64    // for all workers of the room together
	processors []bool   // taken
	coming     []*claim // have chosen this worker, and see to their environment first
	queue      []*claim
	running    []*claim
	shut       bool // nobody can choose this worker
	accounts   int  // of a Mac, for steps on its own system

	background func(do func(context.Context)) // runs something beside, until the coordinator stops
	dividing   bool                           // somebody does that at the moment
	hurry      chan struct{}                  // it has to be done again now
}

// given is what the owner says about a machine, for all workers there.
type given struct {
	ledger.Said
	part bool // containers are only a part of what runs there, so what is said is not about them alone
}

// memory is what steps can have on a worker: what the owner says, or the usual part.
func (g given) memory(w ledger.Worker) int64 {
	switch {
	case w.Number > 0:
		return cmp.Or(g.Memory, w.Virtual) - ownMemory
	case w.HasMacs():
		return cmp.Or(g.Memory, w.UsualMemory) - engine.MacOSMemory
	case g.Memory == 0:
		return w.UsualMemory
	case g.part && !w.OnMac():
		return min(g.Memory, w.UsualMemory) // the engine can have less than its Mac
	}
	return g.Memory
}

func (w *worker) memory() int64   { return w.room.given.Load().memory(w.Worker) }
func (w *worker) processors() int { return cmp.Or(w.room.given.Load().Processors, w.UsualProcessors) }

const (
	// What is set aside for a step that never ran. It also gets what nobody else needs.
	usualMemory     = 1 << 30
	usualProcessors = 1

	// moreMemory is what a step keeps beyond what it uses at the moment, so that it can go on growing
	// until the memory is divided again. No step has less.
	moreMemory  = 256 << 20
	slight      = 64 << 20 // is no reason to change a limit
	divideEvery = 2 * time.Second
	divideTime  = 10 * time.Second // for a worker to answer meanwhile
)

// A need is what a step asks for.
type need struct {
	memory     int64
	declared   bool // the memory, by the project. It belongs to the step from its beginning to its end
	processors int  // zero stands for all

	// In a machine with macOS, the memory cannot change while the step runs, declared or not.
	fixed bool
	more  int64 // that it gets as well, if it is free when it begins
}

// firm says whether the memory of a step stays as it is from its beginning to its end.
func (n need) firm() bool { return n.declared || n.fixed }

// A share is which processors a step got. They are set aside for it. The spare ones were free when
// it started, and it may use them too, until a later step gets them and both do.
type share struct {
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

	limit  int64 // the memory that it can use now, which can include some that is lent to it
	held   int64 // what it used when somebody looked last
	taken  int64 // what its virtual machine had taken then, which is not given back
	begun  bool  // from here on, the engine has to be told of another limit
	unsure bool  // the engine may have a smaller limit than this one

	refused bool // instead of granted, because its worker gives less by now than it has declared
}

// left says how much longer a step runs, as far as anyone can tell.
func (c *claim) left() time.Duration {
	return max(c.takes-time.Since(c.since), c.takes/10, time.Second)
}

// needs is the memory of a step that it can go on with. Nobody has more than there is, or was when it began.
func (c *claim) needs() int64 {
	memory := c.memory
	switch {
	case c.fixed && c.limit > 0:
		return c.limit
	case !c.firm() && c.held > 0:
		memory = max(memory, c.held+moreMemory)
	}
	return min(memory, max(c.wants.memory(), c.limit))
}

// keeps is the memory of a step that nobody else gets. The rest of its limit is lent, if there is more.
func (c *claim) keeps() int64 {
	if c.firm() {
		return c.needs()
	}
	return max(c.needs(), min(c.taken, max(c.wants.memory(), c.limit)))
}

// allowed is a limit as an engine needs it. What a step has not declared is a guess, which changes. So the
// step is not told, and when it needs more, it gets slower first: half as much again can be swapped out.
func (c *claim) allowed(limit int64) engine.Memory {
	switch {
	case c.declared:
		return engine.Memory{Limit: limit}
	case c.fixed: // it never gets more, so more of it can be swapped out
		return engine.Memory{Limit: limit, Swap: 2 * limit, Hidden: true}
	}
	return engine.Memory{Limit: limit, Swap: limit / 2, Hidden: true}
}

func newRoom(background func(func(context.Context))) *room {
	r := &room{background: background, hurry: make(chan struct{}, 1)}
	r.given.Store(&given{})
	return r
}

// give lets the workers on one machine, which share a room, have what the owner says. The first of them
// stands for the machine. Steps that run keep what they need. What they were lent beyond that goes back if it
// is too much by now, and the next ones wait until there is room for them.
func give(all []*worker, said ledger.Said) {
	r := all[0].room
	r.mu.Lock()
	defer r.mu.Unlock()
	r.given.Store(&given{said, len(all) > 1})
	r.memory = 0
	for _, w := range all { // containers can have only a part of what the Mac has
		r.memory = max(r.memory, w.memory()+w.beside())
	}
	r.processors = make([]bool, all[0].processors())
	for _, c := range r.running {
		r.take(c.share, true)
		c.unsure = !c.firm() // so that also one that is alone gets more, or less
	}
	r.serve()
	r.keepDivided()
}

// take notes which processors a step has or gives back, as far as they are still for steps.
func (r *room) take(s share, has bool) {
	for _, p := range s.processors {
		if p < len(r.processors) {
			r.processors[p] = has
		}
	}
}

// free is how many processors no step has. It is negative if the owner gives less by now.
func (r *room) free() int {
	n := len(r.processors)
	for _, c := range r.running {
		n -= len(c.share.processors)
	}
	return n
}

// wanted is how many processors a need comes to here. Nobody gets more than there are.
func (r *room) wanted(n need) int {
	if n.processors == 0 {
		return len(r.processors)
	}
	return min(n.processors, len(r.processors))
}

// own is what the machines of these steps take beside them. Two steps in one virtual machine follow each other, and
// so do those of one task on a worker that starts a machine with macOS for each.
func own(claims []*claim) (all int64) {
	type place struct {
		*worker
		*task
	}
	seen := map[place]int64{}
	for _, c := range claims {
		at := place{worker: c.wants}
		if c.wants.HasMacs() {
			at.task = c.task
		}
		if takes := c.wants.own(c.keeps()); takes > seen[at] {
			all, seen[at] = all+takes-seen[at], takes
		}
	}
	return all
}

// fit says whether there is enough memory for what these steps keep.
func (r *room) fit(claims []*claim) bool {
	all, on := own(claims), map[*worker]int64{}
	for _, c := range claims {
		all += c.keeps()
		on[c.wants] += c.keeps()
		if on[c.wants] > c.wants.memory() { // the engine for containers can have less than its Mac
			return false
		}
	}
	return all <= r.memory
}

// shares says how much memory each of these steps can use: what it keeps, and an equal part of what
// nobody keeps. That is lent to those that have not declared what they need. There are no shares if
// the memory is not enough.
func (r *room) shares(claims []*claim) map[*claim]int64 {
	if !r.fit(claims) {
		return nil
	}
	type borrowers struct {
		free   int64
		claims []*claim
	}
	all, on, free, borrowing := map[*claim]int64{}, map[*worker]*borrowers{}, r.memory-own(claims), 0
	for _, c := range claims {
		if on[c.wants] == nil {
			on[c.wants] = &borrowers{free: c.wants.memory()}
		}
		all[c] = c.keeps()
		free -= all[c]
		on[c.wants].free -= all[c]
		if c.wants.Number > 0 { // it is the only one there
			on[c.wants].free = min(on[c.wants].free, max(0, c.needs()+lentMemory-all[c]))
		}
		if !c.firm() {
			on[c.wants].claims = append(on[c.wants].claims, c)
			borrowing++
		}
	}
	for _, c := range claims { // which cannot be given later, and not be taken back
		if more := min(c.more, free, on[c.wants].free); c.limit == 0 && more > 0 {
			all[c] += more
			free -= more
			on[c.wants].free -= more
		}
	}
	// Those whose worker has the least for each come first, so that the others get what is left.
	groups := slices.DeleteFunc(slices.Collect(maps.Values(on)), func(b *borrowers) bool { return len(b.claims) == 0 })
	slices.SortFunc(groups, func(a, b *borrowers) int {
		return cmp.Compare(a.free/int64(len(a.claims)), b.free/int64(len(b.claims)))
	})
	for _, group := range groups {
		each := min(free/int64(borrowing), group.free/int64(len(group.claims)))
		for _, c := range group.claims {
			all[c] += each
			free -= each
			borrowing--
		}
	}
	return all
}

// unlimited is the memory on a worker that is in no step's limit. After a restart, there are steps that
// run and have not come yet. A virtual machine takes memory before its step has a limit.
func (r *room) unlimited(on *worker) int64 {
	all := slices.Concat(r.running, r.coming, r.queue)
	free, there := r.memory-own(all), on.memory()
	for _, c := range all {
		free -= c.limit
		if c.wants == on {
			there -= c.limit
		}
	}
	return min(free, there)
}

// next is the first in the queue, if a step more can run and there are processors for it.
func (r *room) next() *claim {
	if len(r.queue) == 0 || len(r.running) >= maxSteps || r.wanted(r.queue[0].need) > r.free() {
		return nil
	}
	return r.queue[0]
}

// serve gives the first in the queue what they need, as long as that is there, and says whether
// anybody got something. What is lent to others is not there. Must be called with mu held.
func (r *room) serve() (served bool) {
	for {
		if len(r.queue) > 0 && r.queue[0].firm() && r.queue[0].memory > r.queue[0].wants.memory() {
			r.queue[0].refused = true
			close(r.queue[0].granted)
			r.queue = r.queue[1:]
			continue
		}
		c := r.next()
		if c == nil {
			return served
		}
		free := r.unlimited(c.wants)
		if c.keeps() > free {
			return served
		}
		c.limit = max(c.keeps(), min(r.shares(append(slices.Clone(r.running), c))[c], free))
		processors := r.wanted(c.need)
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
		c.since = time.Now()
		r.running = append(r.running, c)
		r.queue = r.queue[1:]
		close(c.granted)
		served = true
	}
}

// keepDivided divides the memory again and again as long as several steps share it or one waits for
// it. When one is left, it gets all of it, except in a virtual machine, where it gets more as it needs
// more. Must be called with mu held.
func (r *room) keepDivided() {
	needed := func() bool {
		return len(r.queue) > 0 || len(r.running) > 1 || r.over() ||
			slices.ContainsFunc(r.running, func(c *claim) bool { return c.unsure || c.wants.Number > 0 && !c.firm() })
	}
	if r.dividing {
		select {
		case r.hurry <- struct{}{}:
		default:
		}
		return
	}
	if !needed() {
		return
	}
	r.dividing = true
	r.background(func(ctx context.Context) {
		for {
			r.divide(ctx)
			r.mu.Lock()
			if !needed() || ctx.Err() != nil {
				r.dividing = false
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
			select {
			case <-r.hurry:
			case <-time.After(divideEvery):
			case <-ctx.Done():
			}
		}
	})
}

// over says whether the steps have more than there is, because the owner gives less than when they began.
func (r *room) over() bool {
	all := own(r.running)
	for _, c := range r.running {
		all += c.limit
	}
	return all > r.memory
}

// plan says how the memory is to be divided, so that the next in the queue gets something if it can.
func (r *room) plan() (shares map[*claim]int64, next *claim) {
	if next = r.next(); next != nil {
		if shares = r.shares(append(slices.Clone(r.running), next)); shares != nil {
			return shares, next
		}
	}
	if shares = r.shares(r.running); shares == nil && r.over() {
		shares = map[*claim]int64{}
		for _, c := range r.running {
			shares[c] = min(c.limit, c.keeps())
		}
	}
	return shares, nil
}

// divide looks at what the steps use now and changes their limits. All limits together are never more
// than there is, also when a worker stops answering in between: first some get less, and then others
// get more. A step gets less only when it is known what it uses.
//
// When the coordinator stops, its tasks give their claims back and their steps go on. So nobody gets
// anything from then on.
func (r *room) divide(coordinator context.Context) {
	ctx, cancel := context.WithTimeout(coordinator, divideTime)
	defer cancel()
	seen := r.look(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	for more := true; more && coordinator.Err() == nil; more = r.serve() {
		shares, next := r.plan()
		r.limit(ctx, shares, func(c *claim, share int64) bool {
			return share < c.limit && (seen[c] || !c.begun) && (next != nil || c.limit-share > slight)
		})
	}
	if coordinator.Err() != nil {
		return
	}
	shares, _ := r.plan()
	r.limit(ctx, shares, func(c *claim, share int64) bool {
		return share-c.limit > slight || c.unsure && share >= c.limit
	})
}

// look asks what each step uses that can have something lent, and says of which it is known.
func (r *room) look(ctx context.Context) map[*claim]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[*claim]bool{}
	var asking sync.WaitGroup
	for _, c := range r.running {
		if c.firm() || !c.begun {
			continue
		}
		on, attempt := c.wants, c.attempt
		asking.Go(func() {
			use, err := on.measure(ctx, attempt)
			r.mu.Lock()
			defer r.mu.Unlock()
			if err == nil {
				c.held, c.taken, seen[c] = use.Memory, use.taken, true
			}
		})
	}
	r.without(asking.Wait)
	return seen
}

// without does something that takes a while without mu, which has to be held before.
func (r *room) without(do func()) {
	r.mu.Unlock()
	defer r.mu.Lock()
	do()
}

// limit gives those steps their share for which that is right, and waits for their engines. Must be
// called with mu held, which others have meanwhile.
func (r *room) limit(ctx context.Context, shares map[*claim]int64, right func(c *claim, share int64) bool) {
	var asking sync.WaitGroup
	for c, share := range shares {
		if !slices.Contains(r.running, c) || !right(c, share) {
			continue
		}
		more := share >= c.limit
		if more {
			share = min(share, c.limit+max(0, r.unlimited(c.wants)))
			c.limit = share
		}
		if !c.begun {
			c.limit = share
			continue
		}
		on, attempt, memory := c.wants, c.attempt, c.allowed(share)
		asking.Go(func() {
			err := on.limit(ctx, attempt, memory, more)
			r.mu.Lock()
			defer r.mu.Unlock()
			if c.unsure = err != nil; err == nil && !more {
				c.limit = share
			}
		})
	}
	r.without(asking.Wait)
}

// errLess says that a worker's owner gives less memory by now than a step has declared.
var errLess = errors.New("the worker gives less memory by now")

// claim waits for room. waiting is called if there is none within a moment.
func (r *room) claim(ctx context.Context, c *claim, n need, takes time.Duration, waiting func()) error {
	r.mu.Lock()
	c.need, c.takes, c.granted, c.refused = n, takes, make(chan struct{}), false
	r.coming = without(r.coming, c)
	r.queue = append(r.queue, c)
	r.serve()
	r.keepDivided()
	r.mu.Unlock()
	granted := func() error {
		if c.refused {
			return errLess
		}
		return nil
	}
	select {
	case <-c.granted:
		return granted()
	case <-time.After(tick):
		waiting()
	case <-ctx.Done():
	}
	select {
	case <-c.granted:
		return granted()
	case <-ctx.Done():
		r.release(c)
		return context.Cause(ctx)
	}
}

// occupy counts a step from before a restart. Its limit is recorded if it had begun. If not, others can
// have got what it did not keep, and it begins with what it keeps. Which processors it has is not
// recorded, so it takes none away from others.
func (r *room) occupy(c *claim, n need, takes time.Duration, limit int64, begun bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.need, c.takes, c.limit, c.since = n, takes, limit, time.Now()
	c.begun, c.unsure = begun, begun && !n.firm()
	if !begun {
		c.limit = c.keeps()
	}
	r.coming = without(r.coming, c)
	for _, one := range r.coming {
		if one.task == c.task { // c is what was known to run of this task, and its command comes later
			one.limit, one.memory = 0, usualMemory
		}
	}
	r.running = append(r.running, c)
	r.keepDivided()
}

// begin says which limit a step begins with. The engine learns of each later change.
func (r *room) begin(c *claim) engine.Memory {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.begun = true
	return c.allowed(c.limit)
}

// has is the limit of a step now.
func (r *room) has(c *claim) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return c.limit
}

// release gives back what a claim has, or takes it out of the queue. A second time has no effect.
func (r *room) release(c *claim) { r.giveBack(c, false) }

// pause gives back what a step has whose attempt is over, and keeps its place, because the next attempt can
// follow. An account or a virtual machine that seemed free in between would get another step.
func (r *room) pause(c *claim) { r.giveBack(c, true) }

func (r *room) giveBack(c *claim, comes bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Contains(r.running, c) {
		r.take(c.share, false)
	}
	r.coming, r.queue, r.running = without(r.coming, c), without(r.queue, c), without(r.running, c)
	if c.share, c.limit, c.held, c.taken, c.begun, c.unsure = (share{}), 0, 0, 0, false, false; comes {
		r.coming = append(r.coming, c)
	}
	r.serve()
	r.keepDivided()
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

// all is the memory that the owner gives to tugg.
func (r *room) all() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memory
}

// chosen says whether any step has a worker, or is to have it.
func (r *room) chosen(w *worker) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(slices.Concat(r.coming, r.queue, r.running), func(c *claim) bool { return c.wants == w })
}

// tasks are those that have chosen a worker of the room.
func (r *room) tasks() (all []*task) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range slices.Concat(r.coming, r.queue, r.running) {
		if c.task != nil {
			all = append(all, c.task)
		}
	}
	return all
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
// Zero means that there is room now. What is lent counts as free, because it is taken back.
func (r *room) when(on *worker, n need, ahead []*claim) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := append(slices.Concat(r.coming, r.queue, ahead), &claim{need: n, wants: on})
	processors, before := 0, time.Duration(0)
	for _, c := range all {
		processors, before = processors+r.wanted(c.need), before+c.takes
	}
	fit := func(beside []*claim) bool {
		free := len(r.processors)
		for _, c := range beside {
			free -= len(c.share.processors)
		}
		return len(beside)+len(all) <= maxSteps && processors <= free && r.fit(slices.Concat(beside, all))
	}
	if fit(r.running) {
		return 0
	}
	running := slices.Clone(r.running)
	slices.SortFunc(running, func(a, b *claim) int { return int(a.left() - b.left()) })
	var last time.Duration
	for i, c := range running {
		if last = c.left(); fit(running[i+1:]) {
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
		if c.wants != nil && c.wants.IsAccount() {
			taken[c.wants] = true
		}
	}
	return max(0, r.accounts-len(taken))
}

// first returns those of the claims that came earlier which get their part of this room first. A
// step for the Mac itself needs an account as well, and only some machines with macOS can run at once. While there
// is no place for it, it keeps nobody from the memory. free is how many accounts are left after them.
func (r *room) first(before []*claim) (ahead []*claim, free int) {
	free = r.freeAccounts()
	macs := 0
	for _, b := range before {
		if b.wants == nil || b.wants.room != r {
			continue
		}
		switch {
		case b.wants.IsAccount():
			if free == 0 {
				continue
			}
			free--
		case b.wants.HasMacs():
			if macs++; macs+r.on(b.wants) > b.wants.atOnce() {
				continue
			}
		}
		ahead = append(ahead, b)
	}
	return ahead, free
}

// turn says how long it takes until a worker can run another step, if it runs only one or two at a time. The steps
// of one task follow each other.
func (r *room) turn(w *worker, ahead []*claim) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	places := make([]time.Duration, w.atOnce())
	at := map[*task]int{}
	add := func(c *claim, takes time.Duration) {
		if c.wants != w {
			return
		}
		place, has := at[c.task]
		if !has || c.task == nil {
			place = slices.Index(places, slices.Min(places))
			at[c.task] = place
		}
		places[place] += takes
	}
	for _, c := range r.running {
		add(c, c.left())
	}
	for _, c := range slices.Concat(ahead, r.coming, r.queue) {
		add(c, max(c.takes, time.Second))
	}
	return slices.Min(places)
}

// on is how many tasks have a worker, or have chosen it.
func (r *room) on(w *worker) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	tasks, others := map[*task]bool{}, 0
	for _, c := range slices.Concat(r.coming, r.queue, r.running) {
		if c.wants != w {
			continue
		}
		if c.task == nil {
			others++
		} else {
			tasks[c.task] = true
		}
	}
	return len(tasks) + others
}

// use says how much memory no step keeps, and what runs, the oldest first.
func (r *room) use() (free int64, running []claim) {
	r.mu.Lock()
	defer r.mu.Unlock()
	free = r.memory - own(r.running)
	for _, c := range r.running {
		free -= c.keeps()
		running = append(running, *c)
	}
	return max(0, free), running
}

// expect says what a step needs, from what its last runs used.
func expect(runs []ledger.Attempt, s api.Settings) need {
	var held int64
	var busy float64
	for _, a := range runs {
		u := a.Ending.Usage
		held = max(held, u.Held)
		if a.Ending.Memory > 0 { // it needs more than it had
			held = max(held, a.Memory)
		}
		if u.Duration > time.Second { // a shorter run is mostly its start
			busy = max(busy, u.Processor.Seconds()/u.Duration.Seconds())
		}
	}
	n := need{memory: usualMemory, processors: cmp.Or(s.CPUs, usualProcessors)}
	if held > 0 {
		n.memory = max(held/5*6, moreMemory)
	}
	if s.Memory > 0 {
		n.memory, n.declared = s.Memory, true
	}
	if used := max(1, int(math.Round(busy))); len(runs) > 0 && (s.CPUs == 0 || used < s.CPUs) {
		n.processors = used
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
