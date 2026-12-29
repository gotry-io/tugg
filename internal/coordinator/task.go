package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/step"
)

const (
	processes        = 4096            // at once in one step
	measuredRuns     = 5               // how many earlier runs say what a step needs
	maxInterruptions = 2               // after which a step is not run again by itself
	maxDamaged       = 2               // times that files are sent again
	tellAfter        = 2 * time.Second // what takes so long
	registryTries    = 6
	quickTries       = 3 // if another worker can run the command
	cleaningTime     = 30 * time.Second
	exitKilled       = 137 // what the engines and shells say of a process that was killed
	storeVolume      = "files-"
	cacheVolume      = "cache-"
)

// A task is one command of a project, while it is being worked on.
type task struct {
	c       *Coordinator
	record  api.Task
	request api.Request
	journal *journal
	ctx     context.Context
	cancel  context.CancelCauseFunc

	there  *claim           // for the worker on which an attempt goes on
	others bool             // whether more than one worker can run it
	unfit  map[string]error // machines that turned out not to be able to, and why

	mu   sync.Mutex
	uses map[string][]engine.Item // what it needs on each worker
}

// An unfitting error says why a command cannot run on one worker, and perhaps can on another.
type unfitting struct{ error }

// An unable error is a reason why tugg cannot run a command, which says nothing about it.
type unable struct{ error }

// An interrupted error says that nobody knows how a step ended, and why it is not run again.
type interrupted struct{ error }

func (t *task) say(format string, a ...any) {
	// The note is for a person who watches. The task does not depend on it.
	_ = t.journal.add(entry{Kind: api.EventNote}, fmt.Appendf(nil, format, a...))
}

// cause says why the task's context has ended. That the coordinator stops counts from the moment
// at which that begins, although one task learns of it before another. Otherwise a task that does
// not know yet takes the room that another one leaves, or takes the end of its attempt for a loss.
func (t *task) cause() error {
	if t.c.ctx.Err() != nil {
		return context.Cause(t.c.ctx)
	}
	return context.Cause(t.ctx)
}

func (t *task) run() {
	ending, err := t.work()
	record := t.record
	record.Waits = ""
	switch cause := t.cause(); {
	case errors.Is(cause, errClosed) && err != nil:
		return // the next coordinator goes on with it
	case errors.Is(cause, errCanceled) && err != nil:
		record.State, record.Reason = api.Canceled, "it was canceled"
	case errors.As(err, &interrupted{}):
		record.State, record.Reason = api.Interrupted, err.Error()
	case err != nil:
		record.State, record.Reason = api.Unable, err.Error()
	default:
		t.judge(&record, ending)
	}
	record.Ended = time.Now().UTC()
	// If one of these fails, the task is still open, and the next coordinator comes to the same end.
	if t.journal.sync() != nil {
		return
	}
	open, err := t.c.ledger.EndTask(record)
	if err != nil {
		return
	}
	for _, a := range open {
		if w := t.c.worker(a.Worker); w != nil {
			t.clean(w, a.ID)
		}
	}
}

// judge says what the record of an ending means.
func (t *task) judge(record *api.Task, e *runner.Ending) {
	record.Exit = e.Exit
	record.State = api.Failed
	switch {
	case e.Succeeded():
		record.State, record.Outputs = api.Succeeded, e.Outputs
	case e.Problem != "":
		record.State, record.Reason = api.Unable, e.Problem
	case len(e.Damaged) > 0:
		record.State, record.Reason = api.Unable, fmt.Sprintf("%d files arrive damaged on the worker, also when they are sent again", len(e.Damaged))
	case e.Limit == runner.Time:
		record.Reason = fmt.Sprintf("it reached the time limit of %v", t.request.Step.TimeLimit)
	case e.Limit == runner.Disk:
		record.Reason = fmt.Sprintf("less than %s were free on the disk of %s", megabytes(api.UsualKeepFree), record.Worker)
	case e.Memory > 0:
		record.Reason = fmt.Sprintf("it ran out of memory: the limit ended %d of its processes", e.Memory)
	case e.Exit != 0:
		record.Reason = fmt.Sprintf("it ended with exit code %d", e.Exit)
	default:
		record.Reason = "these outputs do not exist: " + strings.Join(e.Missing, ", ")
	}
}

// A plan is a step together with where and how it runs.
type plan struct {
	step.ID
	name       string // under which earlier runs are found
	claim      *claim
	worker     *worker
	source     engine.Source
	step       runner.Step
	settings   api.Settings
	mounts     []engine.Mount
	own        []string // directories of which an attempt needs one for itself
	keep       string   // the environment to make of it
	repeatable bool
}

func short(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// scope names a project in one of its environments. Caches belong to both, and so does what is known of
// a command.
func scope(r api.Request) string {
	if r.Environment.Name == "" {
		return r.Project
	}
	return r.Project + "\n" + r.Environment.Name // no project has a line break in its name
}

// errTaken says that other programs have taken the memory that a step needs, before it began.
var errTaken = errors.New("other programs need the memory")

func (t *task) work() (*runner.Ending, error) {
	for {
		w, mine, err := t.choose()
		if err != nil {
			return nil, err
		}
		if len(t.c.hosts()) > 1 {
			t.say("It runs on %s.", w.Machine())
		}
		t.record.Worker = w.Machine()
		if err := t.waits("Preparing on " + w.Machine() + "."); err != nil {
			return nil, err
		}
		ending, err := t.workOn(w, mine)
		w.rest()
		w.room.release(mine)
		t.c.change(false)
		t.c.makeRoomAfter(w)
		if errors.Is(err, errTaken) || errors.Is(err, errLess) {
			continue
		}
		var why unfitting
		if errors.As(err, &why) {
			if t.unfit == nil {
				t.unfit = map[string]error{}
			}
			t.unfit[w.Machine()] = why.error
			if t.others {
				t.say("%s cannot run it: %v. The task looks for another worker.", w.Machine(), why)
			}
			continue
		}
		if !errors.Is(err, errGone) {
			return ending, err
		}
		t.say("%s was removed from the workers. The task looks for another one.", w.Machine())
	}
}

func (t *task) workOn(w *worker, mine *claim) (*runner.Ending, error) {
	r := t.request
	chosen := time.Now()
	if w.Number > 0 {
		if err := t.use(w.host, engine.Item{Kind: kindDisk, ID: strconv.Itoa(w.Number)}); err != nil {
			return nil, err
		}
		if err := t.start(w, mine); err != nil {
			return nil, err
		}
	}
	for {
		p := plan{name: "run: " + r.Command, claim: mine, worker: w, step: r.Step, settings: r.Settings, repeatable: r.Settings.Repeatable}
		p.mounts = []engine.Mount{{Volume: storeVolume + short(r.Project), Path: runner.Inside.Store, ReadOnly: true}}
		for _, dir := range r.Step.Caches {
			owner := short(scope(r))
			switch {
			case strings.HasPrefix(dir, runner.Inside.Work+"/") && !w.HasMacs(): // whose machines get copies
				p.own = append(p.own, dir)
				continue
			case slices.Contains(r.Environment.Shared, dir):
				owner = "shared"
			}
			p.mounts = append(p.mounts, engine.Mount{Volume: cacheVolume + owner + "-" + short(dir), Path: dir})
		}
		var ending *runner.Ending
		base, user, err := t.environment(p)
		if err == nil && time.Since(chosen) >= lookEvery {
			err = t.recheck(w, mine)
		}
		if err == nil {
			p.source, p.step.User = base.source, user
			p.ID = step.Of(base.id, p.step)
			ending, err = t.finish(p)
		}
		if errors.Is(err, engine.ErrUnknown) { // each time counts as an interruption, so this ends
			t.say("The environment has disappeared from %s and is made again.", w.Machine())
			continue
		}
		return ending, err
	}
}

// recheck looks at the worker again, because making an environment can take minutes. Processors that
// are busy by now only make the step slower. An attempt at the command that goes on from before a
// restart is not in question.
func (t *task) recheck(w *worker, mine *claim) error {
	if going, err := t.c.ledger.Going(t.record.ID); err != nil || going.Worker != "" {
		return err
	}
	if now, known := w.lookNow(t.ctx); known && taken(now, mine.need, w, busyPatience) {
		return errTaken
	}
	return nil
}

type base struct {
	id     step.ID
	source engine.Source
}

// environment makes sure that the worker has the environment.
func (t *task) environment(p plan) (base, string, error) {
	w, want := p.worker, t.request.Environment
	image, err := t.c.ledger.Image(want.Image, w.Architecture)
	if err != nil && !errors.Is(err, ledger.ErrUnknown) {
		return base{}, "", err
	}
	if image.Pinned == "" || t.request.Refresh || w.OnMac() { // each Mac has its own, and it changes with an update
		if image, err = t.ownImage(w, want.Image); err != nil {
			return base{}, "", err
		}
		if err := t.c.ledger.SetImage(want.Image, w.Architecture, image); err != nil {
			return base{}, "", err
		}
		t.request.Refresh = false
	}
	stages := t.stages(image.Pinned, w.Architecture)
	last := len(stages) - 1
	install := func(i int) error { return t.install(p, stages[i-1].source, stages[i].id, i, last, image.User) }
	// An attempt from before a restart comes to its end first, and waits for nobody. It has its memory, and
	// whoever makes the environment can be waiting for that.
	going, err := t.c.ledger.Going(t.record.ID)
	if err != nil {
		return base{}, "", err
	}
	if going.Worker != "" && going.Name == p.name {
		return stages[last], image.User, nil // if its environment is gone, it says so
	}
	if i := slices.IndexFunc(stages, func(s base) bool { return string(s.id) == going.Step }); i > 0 {
		if err := install(i); err != nil {
			return base{}, "", err
		}
	}
	done, err := t.c.makingOnly(t.ctx, w.Name+" "+string(stages[last].id))
	if err != nil {
		return base{}, "", err
	}
	defer done()
	needs := imageItem(image.Pinned)
	for _, s := range stages[1:] {
		needs = append(needs, engine.Item{Kind: engine.KindEnvironment, ID: s.id.Short()})
	}
	if err := t.use(w, needs...); err != nil {
		return base{}, "", err
	}
	there := map[string]bool{}
	if err := w.do(t.ctx, t.say, func(ctx context.Context, e engine.Engine) error {
		items, err := e.List(ctx)
		for _, i := range items {
			there[i.ID] = there[i.ID] || i.Kind == engine.KindEnvironment && !i.Useless
		}
		return err
	}); err != nil {
		return base{}, "", err
	}
	have := last
	for have > 0 && !there[stages[have].id.Short()] {
		have--
	}
	if have == 0 {
		if _, err := t.ownImage(w, image.Pinned); err != nil {
			return base{}, "", err
		}
	}
	for i := have + 1; i <= last; i++ {
		if err := install(i); err != nil {
			return base{}, "", err
		}
	}
	return stages[last], image.User, nil
}

// imageItem is what an image is on a worker. A Mac has none.
func imageItem(name string) []engine.Item {
	if id := engine.ImageID(name); id != "" {
		return []engine.Item{{Kind: engine.KindImage, ID: id}}
	}
	return nil
}

// install makes a stage of the environment, the i-th of all, from the one before it.
func (t *task) install(p plan, from engine.Source, id step.ID, i, all int, user string) error {
	in := t.request.Environment.Install[i-1]
	t.say("Making the environment, %d of %d: %s", i, all, in.Run)
	q := p
	q.own = nil
	q.ID, q.name, q.source, q.keep = id, "install: "+in.Run, from, id.Short()
	q.claim = &claim{task: t, doing: "installing: " + in.Run, wants: p.worker}
	q.step = runner.Step{
		Command: []string{"sh", "-c", in.Run}, Files: in.Files, User: user, Outside: p.step.Outside,
		Caches: slices.DeleteFunc(slices.Clone(p.step.Caches), func(dir string) bool { return slices.Contains(p.own, dir) }),

		TimeLimit: api.UsualTime, LogLimit: api.UsualLog, KeepFree: api.UsualKeepFree,
	}
	// It gets things from the network and puts them into a container, and into nothing else.
	q.settings, q.repeatable = api.Settings{}, true
	ending, err := t.finish(q)
	p.worker.room.release(q.claim)
	if err != nil {
		return err
	}
	if !ending.Succeeded() {
		var record api.Task
		t.judge(&record, ending)
		return unable{fmt.Errorf("the environment cannot be made, because of %q: %s", in.Run, record.Reason)}
	}
	return nil
}

// ownImage makes sure that the worker has the image that the task asks for, under this name. Other tasks
// that ask for it learn whether the worker can get it.
func (t *task) ownImage(w *worker, name string) (ledger.Image, error) {
	image, err := t.image(w, name)
	if lacking := errors.As(err, new(unfitting)); err == nil || lacking && !w.OnMac() { // a Mac says itself what it has
		w.lacks(t.request.Environment.Image, lacking)
	}
	return image, err
}

// image makes sure that the worker has an image. A registry that does not answer is asked
// again for about a minute, as BuildKit does for some seconds.
func (t *task) image(w *worker, name string) (ledger.Image, error) {
	pause := t.c.pause
	for try := 1; ; try++ {
		var image engine.Image
		told := time.AfterFunc(tellAfter, func() { t.say("%s", w.getting(name)) })
		err := t.unlessFull(w, func() error {
			return w.do(t.ctx, t.say, func(ctx context.Context, e engine.Engine) error {
				var err error
				if image, err = e.Resolve(ctx, name); err != nil && !errors.Is(err, engine.ErrNoImage) && !errors.Is(err, engine.ErrFull) {
					if _, silent := e.Describe(ctx); silent == nil {
						return fmt.Errorf("%w: %w", errStop, err) // the worker answers, the registry does not
					}
				}
				return err
			})
		})
		told.Stop()
		switch {
		case err == nil:
			return ledger.Image{Pinned: image.Name, User: image.User}, nil
		case errors.Is(err, engine.ErrNoImage) && w.OnMac():
			return ledger.Image{}, unfitting{fmt.Errorf("%s: %w", w.Machine(), err)}
		case errors.Is(err, engine.ErrNoImage):
			return ledger.Image{}, unable{fmt.Errorf("the image %s cannot be fetched: %w. If it needs a login, docker login or podman login on the computer of the coordinator gives it to tugg", name, err)}
		case !errors.Is(err, errStop):
			return ledger.Image{}, err
		case try == registryTries || t.others && try == quickTries:
			if w.OnMac() {
				return ledger.Image{}, unfitting{fmt.Errorf("%s cannot be used on %s: %w", called(name), w.Machine(), plain(err))}
			}
			return ledger.Image{}, unfitting{fmt.Errorf("the registry of the image %s cannot be reached from %s: %w", name, w.Machine(), plain(err))}
		}
		if w.OnMac() {
			t.say("%s cannot be used on %s: %v. Trying again in %v.", called(name), w.Machine(), plain(err), pause)
		} else {
			t.say("The registry of %s does not answer. Trying again in %v.", name, pause)
		}
		select {
		case <-time.After(pause):
		case <-t.ctx.Done():
			return ledger.Image{}, t.cause()
		}
		pause *= 2
	}
}

// plain leaves out the mark that an error has only for do.
func plain(err error) error {
	if all, ok := err.(interface{ Unwrap() []error }); ok && errors.Is(err, errStop) {
		return errors.Join(slices.DeleteFunc(slices.Clone(all.Unwrap()), func(one error) bool { return one == errStop })...)
	}
	return err
}

// A verdict says what follows from the attempts at a step so far.
type verdict struct {
	carryOn *ledger.Attempt // this attempt has not ended
	ending  *runner.Ending  // this is the result
	again   []string        // send these contents again
	why     string          // why it runs again
}

// maxNamed is how many of the names that a step looked up a message has.
const maxNamed = 3

func usedNetwork(n runner.Network) string {
	switch {
	case n.Packets == 0 && n.Unwatched != "":
		return "and it is not known whether it had used the network (" + n.Unwatched + ")"
	case len(n.Names) > maxNamed:
		return fmt.Sprintf("after it had used the network (%s and others)", strings.Join(n.Names[:maxNamed], ", "))
	case len(n.Names) > 0:
		return "after it had used the network (" + strings.Join(n.Names, ", ") + ")"
	case n.First != "":
		return "after it had used the network (" + n.First + ")"
	}
	return "after it had used the network"
}

func judgeAttempts(all []ledger.Attempt, p plan) (verdict, error) {
	if len(all) == 0 {
		return verdict{}, nil
	}
	lost, damaged := 0, 0
	for _, a := range all {
		if a.State == ledger.Lost {
			lost++
		}
		if a.Ending != nil && len(a.Ending.Damaged) > 0 {
			damaged++
		}
	}
	last := all[len(all)-1]
	switch last.State {
	case ledger.Prepared, ledger.Begun:
		v := verdict{carryOn: &last}
		if len(all) > 1 && all[len(all)-2].Ending != nil {
			v.again = all[len(all)-2].Ending.Damaged
		}
		return v, nil
	case ledger.Lost:
		if last.Ending != nil && last.Ending.Network.Used() && !p.repeatable {
			return verdict{}, interrupted{fmt.Errorf("it was interrupted %s. It may have changed something there; run it again if that does no harm", usedNetwork(last.Ending.Network))}
		}
		if lost > maxInterruptions {
			return verdict{}, interrupted{fmt.Errorf("it was interrupted %d times", lost)}
		}
		return verdict{why: "It was interrupted and runs again."}, nil
	}
	e := last.Ending
	switch {
	case len(e.Damaged) > 0 && damaged <= maxDamaged:
		return verdict{again: e.Damaged, why: "Files on the worker were damaged. They are sent again."}, nil
	case e.Memory > 0 && p.settings.Memory == 0: // the limit was tugg's, and says nothing about the command
		return verdict{}, unable{p.noMemory(last.Memory)}
	case p.keep != "" && e.Succeeded():
		return verdict{}, nil // the environment that it made is gone
	}
	return verdict{ending: e}, nil
}

// noMemory says that a step was ended although its project had not limited its memory.
func (p plan) noMemory(had int64) error {
	what, how := "it", ". The setting memory in tugg.toml says how much a command needs, and then it always has that"
	if p.keep != "" {
		what, how = "the environment cannot be made: "+p.name, ""
	}
	if had+slight >= p.worker.memory() {
		return fmt.Errorf("%s ran out of memory with %s, which is all that %s can give it", what, megabytes(had), p.worker.Machine())
	}
	return fmt.Errorf("%s ran out of memory with %s, because other steps had the rest%s", what, megabytes(had), how)
}

// finish runs a step until there is a result. The step keeps its place on the worker until its claim is released.
func (t *task) finish(p plan) (*runner.Ending, error) {
	p.step.Files = slices.Clone(p.step.Files)
	var made *runner.Ending
	for {
		if made != nil && p.keep != "" && made.Succeeded() {
			return made, nil
		}
		all, err := t.c.ledger.Attempts(t.record.ID, p.name)
		if err != nil {
			return nil, err
		}
		if p.keep != "" { // the same command can be a part of another environment
			all = slices.DeleteFunc(all, func(a ledger.Attempt) bool { return a.Step != string(p.ID) })
		}
		v, err := judgeAttempts(all, p)
		if err != nil || v.ending != nil {
			return v.ending, err
		}
		if p.worker.gone.Err() != nil {
			return nil, errGone
		}
		if v.why != "" {
			t.say("%s", v.why)
		}
		n, takes, err := t.expected(p)
		if err != nil {
			return nil, err
		}
		room := p.worker.room
		a := ledger.Attempt{Task: t.record.ID, Project: scope(t.request), Name: p.name, Step: string(p.ID), Worker: p.worker.Name}
		if v.carryOn != nil {
			a = *v.carryOn
			room.occupy(p.claim, n, takes, a.Memory, a.State == ledger.Begun)
			if err := t.waits(""); err != nil {
				return nil, err
			}
		} else {
			if err := t.claim(p, n, takes); err != nil {
				return nil, err
			}
			a.Memory = room.has(p.claim)
			if a, err = t.c.ledger.NewAttempt(a, len(p.own) > 0); err != nil {
				return nil, err
			}
		}
		room.mark(p.claim, a.ID)
		if t.record.State == api.Waiting {
			t.record.State, t.record.Started = api.Running, time.Now().UTC()
			if err := t.c.ledger.SetTask(t.record); err != nil {
				return nil, err
			}
		}
		made, err = t.attempt(p, a, v.again)
		p.worker.rest()
		room.pause(p.claim)
		t.c.change(false)
		if err != nil {
			return nil, err
		}
	}
}

// expected says what a step needs on its worker, and for how long.
func (t *task) expected(p plan) (n need, takes time.Duration, err error) {
	runs, _, err := t.measured(p.worker, p.name)
	if err != nil {
		return n, 0, err
	}
	takes = usualRun
	e, known, err := t.effort(p.worker, p.name, p.settings.CPUs)
	if known {
		now, _, _ := p.worker.seen(time.Time{})
		takes = e.on(p.worker, now)
	}
	return p.worker.needOf(runs, p.settings), takes, err
}

// claim waits for room for a step on its worker.
func (t *task) claim(p plan, n need, takes time.Duration) error {
	p.claim.most = p.settings.CPUs
	ctx, done := p.worker.within(t.ctx)
	defer done()
	err := p.worker.room.claim(ctx, p.claim, n, takes, func() {
		t.say("%s", waitingFor(p.worker))
		_ = t.waits(waitingFor(p.worker)) // for people, and nothing depends on it
	})
	if err == nil && t.c.ctx.Err() != nil { // the room can be that of a step that goes on
		err = t.cause()
	}
	return errors.Join(err, t.waits(""))
}

// attempt brings one attempt to its end and records that. The ending is nil if there is no
// record of it on the worker.
func (t *task) attempt(p plan, a ledger.Attempt, again []string) (*runner.Ending, error) {
	ending, err := t.carry(p, a, again)
	if errors.Is(err, errGone) {
		return nil, nil // what is known of the attempt was recorded when the worker was removed
	}
	if errors.Is(t.cause(), errClosed) && err != nil {
		return nil, err // the attempt goes on
	}
	state := ledger.Done
	if err != nil || ending.lost {
		state = ledger.Lost
	}
	if err := t.journal.sync(); err != nil {
		return nil, err
	}
	// From here on the step is done. What is still on the worker is not looked at again.
	first, recording := t.c.ledger.EndAttempt(a.ID, state, ending.Ending)
	if recording != nil {
		return nil, recording
	}
	if !first {
		return nil, fmt.Errorf("the attempt %d has a result already", a.ID)
	}
	if a.Slot > 0 {
		p.worker.left(scope(t.request), a.Slot, ending)
	}
	t.clean(p.worker, a.ID)
	if ending.lost {
		return nil, err
	}
	return ending.Ending, err
}

// clean removes an attempt from its worker. If that fails, sweep does it later.
func (t *task) clean(w *worker, attempt int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.ctx), cleaningTime)
	defer cancel()
	link, release, err := w.watched(ctx)
	if err != nil {
		return
	}
	defer release()
	for _, kind := range []engine.Kind{engine.KindAttempt, engine.KindVolume} {
		if err := link.Remove(ctx, engine.Item{Kind: kind, ID: attemptName(attempt)}); err != nil {
			w.drop(link)
			return
		}
	}
}

// A result is the record of an ending, or, if there is none, what is known of the network.
type result struct {
	*runner.Ending
	lost bool
}

func (t *task) carry(p plan, a ledger.Attempt, again []string) (result, error) {
	program, err := p.worker.runner()
	if err != nil {
		return result{lost: true}, err
	}
	c := &carrier{task: t, plan: p, attempt: a, again: again, program: program, helper: helper(program)}
	needs := append(imageItem(p.source.Image), engine.Item{Kind: engine.KindEnvironment, ID: c.helper}, engine.Item{Kind: engine.KindAttempt, ID: attemptName(a.ID)})
	for _, m := range c.mounts(false)[1:] {
		needs = append(needs, engine.Item{Kind: engine.KindVolume, ID: m.Volume})
	}
	if err := t.use(p.worker, needs...); err != nil {
		return result{lost: true}, err
	}
	start := a.State == ledger.Prepared
	var report runner.Report
	gone := false
	for look := 1; ; look++ {
		var missing error // the environment
		if start {
			if missing = c.start(); missing != nil && !errors.Is(missing, engine.ErrUnknown) {
				return result{lost: true}, missing
			}
		}
		err := c.follow()
		if err != nil && !errors.Is(err, engine.ErrUnknown) {
			return result{lost: true}, err
		}
		gone = err != nil
		if report, err = c.collect(); err != nil {
			return result{lost: true}, err
		}
		if missing != nil && !begun(report) {
			// The connection can have broken after the engine was asked for the first time, and it
			// may be starting the container just now. Without the container, it cannot.
			if err := c.do(func(ctx context.Context, e engine.Engine) error {
				return e.Remove(ctx, engine.Item{Kind: engine.KindAttempt, ID: attemptName(a.ID)})
			}); err != nil {
				return result{lost: true}, err
			}
			if report, err = c.collect(); err != nil {
				return result{lost: true}, err
			}
			if !begun(report) {
				return result{lost: true}, missing
			}
			break
		}
		if !gone || look == 2 {
			break
		}
		// There is no container, or it was not started. Somebody can have removed it. But if the
		// volume says that the runner has not begun, the last coordinator was killed around the
		// moment at which it asked the engine. The engine may be starting it just now, and it
		// does no harm to ask again: in one volume, the runner begins once.
		start = !begun(report)
	}
	if !report.Delivered {
		// Somebody has removed the volume too.
		return result{&runner.Ending{Network: runner.Network{Unwatched: "nothing of the attempt is left on the worker"}}, true}, nil
	}
	if !begun(report) {
		return result{lost: true}, nil
	}
	if (report.Ending == nil || report.Ending.Unsure) && !gone {
		// The runner does not see on every kernel what the memory limit has ended, and it can be
		// ended by it too. The engine knows.
		var out bool
		err := c.do(func(ctx context.Context, e engine.Engine) (err error) {
			out, err = e.OutOfMemory(ctx, attemptName(a.ID))
			return err
		})
		switch {
		case errors.Is(err, engine.ErrUnknown):
			gone = true
		case err != nil:
			return result{lost: true}, err
		case report.Ending != nil:
			report.Ending.Settle(out)
		case out:
			report.Ending = &runner.Ending{Exit: exitKilled, Network: *report.Network, Memory: 1}
		}
	}
	if report.Ending == nil {
		return result{&runner.Ending{Network: *report.Network}, true}, nil
	}
	if report.Ending.Unsure { // and there is nobody left to ask
		return result{&runner.Ending{Network: report.Ending.Network}, true}, nil
	}
	if gone {
		t.say("The end of the log can be missing, because the container is gone.")
	}
	if p.keep != "" && report.Ending.Succeeded() {
		if err := c.do(func(ctx context.Context, e engine.Engine) error { return e.Keep(ctx, attemptName(a.ID), p.keep) }); err != nil {
			return result{lost: true}, err
		}
	}
	return result{Ending: report.Ending}, nil
}

// begun says whether the runner may have started the command.
func begun(r runner.Report) bool { return !r.Delivered || r.Ending != nil || r.Network != nil }

// helper names the environment that has only this program.
func helper(program []byte) string {
	sum := sha256.Sum256(program)
	return "runner-" + hex.EncodeToString(sum[:8])
}

// A carrier does the parts of an attempt that need the worker. Each can be repeated.
type carrier struct {
	*task
	plan    plan
	attempt ledger.Attempt
	again   []string
	program []byte
	helper  string // the environment that has only the program
}

func (c *carrier) do(operation func(context.Context, engine.Engine) error) error {
	return c.plan.worker.do(c.ctx, c.say, operation)
}

func (c *carrier) mounts(readOnly bool) []engine.Mount {
	all := append([]engine.Mount{
		{Volume: attemptName(c.attempt.ID), Path: runner.Inside.Attempt},
		{Volume: c.plan.mounts[0].Volume, Path: runner.Inside.Store, ReadOnly: readOnly},
	}, c.plan.mounts[1:]...)
	for _, dir := range c.plan.own {
		all = append(all, engine.Mount{Volume: fmt.Sprintf("%s%s-%s-%d", cacheVolume, short(scope(c.request)), short(dir), c.attempt.Slot), Path: dir})
	}
	return all
}

// talk runs the program that sends and receives, which may have to be brought there first.
func (c *carrier) talk(ctx context.Context, e engine.Engine, does string, readOnly bool) (io.ReadWriteCloser, error) {
	if err := e.Import(ctx, c.helper, runner.InImage, c.program); err != nil {
		return nil, err
	}
	conn, err := e.Talk(ctx, engine.Talk{Environment: c.helper, Command: []string{runner.InImage, does}, Mounts: c.mounts(readOnly)[:2]})
	if errors.Is(err, engine.ErrUnknown) {
		// Somebody has just removed it, and it is brought there again. This is not about the environment of the step.
		return nil, errors.New("the runner has disappeared from the worker")
	}
	return conn, err
}

// start sends what the step needs and has the engine start it. ErrUnknown says that the
// environment is missing.
func (c *carrier) start() error {
	var got runner.Delivered
	if err := c.do(func(ctx context.Context, e engine.Engine) error {
		conn, err := c.talk(ctx, e, "receive", false)
		if err != nil {
			return err
		}
		defer conn.Close()
		if got, err = runner.Deliver(conn, c.plan.step, c.again, c.open); err != nil {
			_, why := io.Copy(io.Discard, conn) // what the runner says is the reason
			return errors.Join(err, why)
		}
		_, err = io.Copy(io.Discard, conn)
		return err
	}); err != nil {
		return err
	}
	c.c.reachedDisk(c.plan.worker, got.Free, got.Disk)
	c.makeRoom(c.plan.worker)
	memory := c.plan.worker.room.begin(c.plan.claim)
	if err := c.c.ledger.BeginAttempt(c.attempt.ID, memory.Limit); err != nil {
		return err
	}
	return c.unlessFull(c.plan.worker, func() error {
		return c.do(func(ctx context.Context, e engine.Engine) error { return c.begin(ctx, e, got.Program, memory) })
	})
}

// begin has the engine start the attempt.
func (c *carrier) begin(ctx context.Context, e engine.Engine, path string, memory engine.Memory) error {
	if c.attempt.Slot > 0 {
		// The attempt that had this slot before may have been given up while its container goes on.
		if err := c.c.sweep(ctx, c.plan.worker.Name, e, false); err != nil {
			return err
		}
		if err := c.plan.worker.settle(ctx, scope(c.request), c.attempt.Slot); err != nil {
			return err
		}
	}
	a := engine.Attempt{
		ID: attemptName(c.attempt.ID), From: c.plan.source, Command: []string{path, "run"}, Mounts: c.mounts(true),
		Memory: memory, Processors: c.processors(), Processes: processes, Network: !c.plan.settings.Offline,
	}
	if c.plan.step.Containers {
		a.Machine = runner.Machine
	}
	return e.Begin(ctx, a)
}

// processors are those that the step may use. For one from before a restart, which are taken by
// others is not known.
func (c *carrier) processors() []int {
	if s := c.plan.claim.share; len(s.processors) > 0 {
		return slices.Concat(s.processors, s.spare)
	}
	all := make([]int, c.plan.worker.processors())
	for i := range all {
		all[i] = i
	}
	return all
}

// follow writes down the log, from where the journal ends to its own end.
func (c *carrier) follow() error {
	return c.do(func(ctx context.Context, e engine.Engine) error {
		return e.Follow(ctx, attemptName(c.attempt.ID), c.journal.from(c.attempt.ID), func(part engine.Entry) error {
			kind := api.EventOutput
			if part.Error {
				kind = api.EventError
			}
			if err := c.journal.add(entry{Kind: kind, Attempt: c.attempt.ID, Position: part.After}, part.Text); err != nil {
				return fmt.Errorf("%w: %w", errStop, err)
			}
			return nil
		})
	})
}

// collect fetches what the runner has recorded, and the outputs.
func (c *carrier) collect() (report runner.Report, err error) {
	err = c.do(func(ctx context.Context, e engine.Engine) error {
		conn, err := c.talk(ctx, e, "send", true)
		if err != nil {
			return err
		}
		defer conn.Close()
		if report, err = runner.Collect(conn, func(f runner.File, r io.Reader) error { return c.c.store.Put(f.Sum, r) }); err != nil {
			_, why := io.Copy(io.Discard, conn)
			return errors.Join(err, why)
		}
		return nil
	})
	return report, err
}

func (t *task) open(f runner.File) (io.ReadCloser, error) {
	r, err := t.c.store.Open(f.Sum)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errStop, err)
	}
	return r, nil
}

// check refuses a request that could not be run.
func (c *Coordinator) check(r api.Request) error {
	if r.Key == "" || r.Project == "" || r.Environment.Image == "" {
		return errors.New("a request has a key, and names a project and an image")
	}
	if r.Step.Containers && r.Environment.System != "" {
		return errors.New("a command on macOS cannot start containers")
	}
	if r.Settings.Memory < 0 || r.Settings.CPUs < 0 {
		return errors.New("a limit cannot be negative")
	}
	if err := r.Step.Validate(); err != nil {
		return err
	}
	all := [][]runner.File{r.Step.Files}
	for _, in := range r.Environment.Install {
		s := runner.Step{Command: []string{in.Run}, Files: in.Files, TimeLimit: 1, LogLimit: 1}
		if err := s.Validate(); err != nil {
			return err
		}
		all = append(all, in.Files)
	}
	for _, files := range all {
		for _, f := range files {
			if f.Link == "" && !c.store.Has(f.Sum, f.Size) {
				return fmt.Errorf("the contents of %s are not here", f.Path)
			}
		}
	}
	return nil
}
