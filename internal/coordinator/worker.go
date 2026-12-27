package coordinator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
)

const (
	maxSteps     = 16                     // at once on one worker
	idle         = time.Minute            // after which a connection nobody uses is closed
	answerTime   = 45 * time.Second       // a busy laptop can take this long
	shortestWait = 500 * time.Millisecond // between two attempts to reach a worker
	longestWait  = 15 * time.Second
	steady       = 2 * time.Second // after which an operation that fails counts as one that had begun well
	patience     = 2 * time.Second // before a person is told
	tries        = 4               // of an operation that fails although the worker answers
)

// A worker is a machine and the connection to it, which exists while it is needed.
type worker struct {
	ledger.Worker
	c     *Coordinator
	room  *room
	mu    sync.Mutex // held while connecting
	link  *link
	users int
	quiet *time.Timer

	state   sync.Mutex
	away    time.Time // since when it has not answered
	problem string
}

// A link is one connection to an engine. Two links are the same if their pointers are.
type link struct{ engine.Engine }

func newWorker(c *Coordinator, w ledger.Worker) *worker {
	return &worker{Worker: w, c: c, room: newRoom(w.Memory, w.Processors)}
}

// connected returns a connection. release has to be called when it is not used any more.
func (w *worker) connected(ctx context.Context) (e *link, release func(), err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.link == nil {
		ctx, cancel := context.WithTimeout(ctx, answerTime)
		defer cancel()
		e, err := w.c.Connect(ctx, w.Worker)
		if err != nil {
			return nil, nil, err
		}
		if err := w.c.sweep(ctx, w.Name, e); err != nil {
			return nil, nil, errors.Join(err, e.Close())
		}
		w.link = &link{e}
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

func (w *worker) whereabouts() (away time.Time, problem string) {
	w.state.Lock()
	defer w.state.Unlock()
	return w.away, w.problem
}

// final are errors that do not go away by trying again.
func final(err error) bool {
	for _, one := range []error{engine.ErrUnknown, engine.ErrRunning, engine.ErrNoImage, errStop} {
		if errors.Is(err, one) {
			return true
		}
	}
	return false
}

// errStop marks an error of our own inside an operation, which is no fault of the worker.
var errStop = errors.New("the operation cannot be completed")

// do runs an operation, which has to be one that can be repeated. While the worker does not
// answer, it waits, however long that takes: a closed laptop comes back.
func (w *worker) do(ctx context.Context, say func(string, ...any), operation func(context.Context, engine.Engine) error) error {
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
				say("%s answers again.", w.Name)
			}
			began := time.Now()
			err = operation(ctx, link)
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
		} else {
			if silent.IsZero() {
				silent = time.Now()
			}
			// Why there is no connection says more than how the last one broke.
			w.setAway(err)
			if !told && time.Since(silent) > patience && ctx.Err() == nil {
				told = true
				say("%s does not answer: %v. The task waits.", w.Name, err)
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
// containers and volumes of attempts that have a result, and all short containers.
func (c *Coordinator) sweep(ctx context.Context, worker string, e engine.Engine) error {
	active, err := c.ledger.Active(worker)
	if err != nil {
		return err
	}
	items, err := e.List(ctx)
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
		old := item.Kind == engine.KindTalk ||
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

// A room is what a worker's owner gives to tugg. Steps get parts of it, in the order in which
// they asked.
type room struct {
	mu         sync.Mutex
	memory     int64 // free
	allMemory  int64
	processors []bool // taken
	steps      int
	queue      []*claim
}

// A need is what a step asks for. Zero memory stands for all of it: nobody knows yet what the
// step uses.
type need struct {
	memory     int64
	processors int // zero stands for all
}

type claim struct {
	need
	granted chan struct{}
	share   share
}

// A share is what a step got.
type share struct {
	memory     int64
	processors []int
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

// serve gives the first in the queue what it needs, as long as that is there. Must be called
// with mu held.
func (r *room) serve() {
	for len(r.queue) > 0 {
		c := r.queue[0]
		memory, processors := c.memory, c.processors
		if memory == 0 || memory > r.allMemory {
			memory = r.allMemory
		}
		if processors == 0 || processors > len(r.processors) {
			processors = len(r.processors)
		}
		if r.steps >= maxSteps || memory > r.memory || processors > r.free() {
			return
		}
		c.share.memory = memory
		for i := range r.processors {
			if len(c.share.processors) < processors && !r.processors[i] {
				r.processors[i] = true
				c.share.processors = append(c.share.processors, i)
			}
		}
		r.memory -= memory
		r.steps++
		r.queue = r.queue[1:]
		close(c.granted)
	}
}

// claim waits for room. waiting is called if there is none at once.
func (r *room) claim(ctx context.Context, n need, waiting func()) (share, func(), error) {
	c := &claim{need: n, granted: make(chan struct{})}
	r.mu.Lock()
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
		return c.share, sync.OnceFunc(func() { r.release(c.share) }), nil
	case <-ctx.Done():
		r.mu.Lock()
		if i := slices.Index(r.queue, c); i >= 0 {
			r.queue = slices.Delete(r.queue, i, i+1)
			r.serve()
			r.mu.Unlock()
		} else {
			r.mu.Unlock()
			r.release(c.share)
		}
		return share{}, nil, context.Cause(ctx)
	}
}

// occupy counts a step that runs already, from before a restart.
func (r *room) occupy(memory int64) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.memory -= memory
	r.steps++
	return sync.OnceFunc(func() { r.release(share{memory: memory}) })
}

func (r *room) release(s share) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.memory += s.memory
	r.steps--
	for _, p := range s.processors {
		r.processors[p] = false
	}
	r.serve()
}

// expect says what a step needs, from what its last runs used.
func expect(runs []ledger.Attempt, declaredMemory int64, declaredCPUs int) need {
	n := need{memory: declaredMemory, processors: declaredCPUs}
	var held, peak int64
	var busy float64
	network := false
	for _, a := range runs {
		u := a.Ending.Usage
		held, peak, busy = max(held, u.Held), max(peak, u.Peak), max(busy, u.Processors)
		network = network || a.Ending.Network.Used()
		if a.Ending.Memory > 0 {
			return n // it needed more than it had, and nobody knows how much
		}
	}
	if len(runs) == 0 {
		return n
	}
	if n.memory == 0 && peak > 0 {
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

func megabytes(n int64) string {
	if n >= 10<<30 || n >= 1<<30 && n%(1<<30) == 0 {
		return fmt.Sprintf("%d GB", n>>30)
	}
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}
