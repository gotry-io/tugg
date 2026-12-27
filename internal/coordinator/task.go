package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
)

const (
	processes        = 4096 // at once in one step
	measuredRuns     = 5    // how many earlier runs say what a step needs
	maxInterruptions = 2    // after which a step is not run again by itself
	maxDamaged       = 2    // times that files are sent again
	registryTries    = 6
	cleaningTime     = 30 * time.Second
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
}

// An unable error is a reason why tugg cannot run a command, which says nothing about it.
type unable struct{ error }

// An interrupted error says that nobody knows how a step ended, and why it is not run again.
type interrupted struct{ error }

func (t *task) say(format string, a ...any) {
	// The note is for a person who watches. The task does not depend on it.
	_ = t.journal.add(entry{Kind: api.EventNote}, fmt.Appendf(nil, format, a...))
}

func (t *task) run() {
	ending, err := t.work()
	record := t.record
	switch cause := context.Cause(t.ctx); {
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
	t.record = record
	for _, a := range open {
		t.c.mu.Lock()
		w := t.c.workers[a.Worker]
		t.c.mu.Unlock()
		if w != nil {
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
	worker     *worker
	source     engine.Source
	step       runner.Step
	settings   api.Settings
	mounts     []engine.Mount
	keep       string // the environment to make of it
	repeatable bool
}

func short(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

func (t *task) work() (*runner.Ending, error) {
	w, err := t.worker()
	if err != nil {
		return nil, err
	}
	t.record.Worker = w.Name
	r := t.request
	for {
		p := plan{name: "run: " + r.Command, worker: w, step: r.Step, settings: r.Settings, repeatable: r.Settings.Repeatable}
		p.mounts = []engine.Mount{{Volume: storeVolume + short(r.Project), Path: runner.Inside.Store, ReadOnly: true}}
		for _, dir := range r.Step.Caches {
			p.mounts = append(p.mounts, engine.Mount{Volume: cacheVolume + short(r.Project) + "-" + short(dir), Path: dir})
		}
		base, user, err := t.environment(p)
		if err != nil {
			return nil, err
		}
		p.source, p.step.User = base.source, user
		p.ID = step.Of(base.id, p.step)
		ending, err := t.finish(p)
		if errors.Is(err, engine.ErrUnknown) {
			t.say("The environment has disappeared from %s and is made again.", w.Name)
			continue
		}
		return ending, err
	}
}

func (t *task) worker() (*worker, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	for _, w := range t.c.workers {
		if t.request.Settings.Memory > w.Memory {
			return nil, unable{fmt.Errorf("it needs %s of memory, and %s gives %s to tugg", megabytes(t.request.Settings.Memory), w.Name, megabytes(w.Memory))}
		}
		return w, nil
	}
	return nil, unable{errors.New("there is no worker; add one with: tugg worker add")}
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
	if image.Pinned == "" || t.request.Refresh {
		if image, err = t.image(w, want.Image); err != nil {
			return base{}, "", err
		}
		if err := t.c.ledger.SetImage(want.Image, w.Architecture, image); err != nil {
			return base{}, "", err
		}
		t.request.Refresh = false
	}
	stages := []base{{step.Base(image.Pinned, w.Architecture), engine.Source{Image: image.Pinned}}}
	for _, in := range want.Install {
		id := step.Installed(stages[len(stages)-1].id, in.Run, in.Files)
		stages = append(stages, base{id, engine.Source{Environment: id.Short()}})
	}
	last := len(stages) - 1
	done, err := t.c.makingOnly(t.ctx, w.Name+" "+string(stages[last].id))
	if err != nil {
		return base{}, "", err
	}
	defer done()
	// They are noted before they are made or looked for. So none can be on the worker that tidy
	// does not know, and tidy does not take one that this task is about to use.
	for _, s := range stages[1:] {
		if err := t.c.ledger.UseEnvironment(w.Name, s.id.Short()); err != nil {
			return base{}, "", err
		}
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
		if _, err := t.image(w, image.Pinned); err != nil {
			return base{}, "", err
		}
	}
	for i := have + 1; i <= last; i++ {
		in := want.Install[i-1]
		t.say("Making the environment, %d of %d: %s", i, last, in.Run)
		q := p
		q.ID, q.name, q.source, q.keep = stages[i].id, "install: "+in.Run, stages[i-1].source, stages[i].id.Short()
		q.step = runner.Step{
			Command: []string{"sh", "-c", in.Run}, Files: in.Files, User: image.User, Caches: p.step.Caches,
			TimeLimit: api.UsualTime, LogLimit: api.UsualLog, KeepFree: api.UsualKeepFree,
		}
		// It gets things from the network and puts them into a container, and into nothing else.
		q.settings, q.repeatable = api.Settings{}, true
		ending, err := t.finish(q)
		if err != nil {
			return base{}, "", err
		}
		if !ending.Succeeded() {
			var record api.Task
			t.judge(&record, ending)
			return base{}, "", unable{fmt.Errorf("the environment cannot be made, because of %q: %s", in.Run, record.Reason)}
		}
	}
	return stages[last], image.User, nil
}

// image makes sure that the worker has an image. A registry that does not answer is asked
// again for about a minute, as BuildKit does for some seconds.
func (t *task) image(w *worker, name string) (ledger.Image, error) {
	pause := time.Second
	for try := 1; ; try++ {
		var image engine.Image
		told := time.AfterFunc(2*time.Second, func() { t.say("Fetching the image %s.", name) })
		err := w.do(t.ctx, t.say, func(ctx context.Context, e engine.Engine) error {
			var err error
			if image, err = e.Resolve(ctx, name); err != nil && !errors.Is(err, engine.ErrNoImage) {
				if _, silent := e.Describe(ctx); silent == nil {
					return fmt.Errorf("%w: %w", errStop, err) // the worker answers, the registry does not
				}
			}
			return err
		})
		told.Stop()
		switch {
		case err == nil:
			return ledger.Image{Pinned: image.Name, User: image.User}, nil
		case errors.Is(err, engine.ErrNoImage):
			return ledger.Image{}, unable{fmt.Errorf("the image %s cannot be fetched: %w", name, err)}
		case !errors.Is(err, errStop):
			return ledger.Image{}, err
		case try == registryTries:
			return ledger.Image{}, unable{fmt.Errorf("the registry of the image %s cannot be reached from %s: %w", name, w.Name, err)}
		}
		t.say("The registry of %s does not answer. Trying again in %v.", name, pause)
		select {
		case <-time.After(pause):
		case <-t.ctx.Done():
			return ledger.Image{}, context.Cause(t.ctx)
		}
		pause *= 2
	}
}

// A verdict says what follows from the attempts at a step so far.
type verdict struct {
	carryOn    *ledger.Attempt // this attempt has not ended
	ending     *runner.Ending  // this is the result
	again      []string        // send these contents again
	everything bool            // run it with all the memory there is
	why        string          // why it runs again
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
			n, what := last.Ending.Network, "after it had used the network"
			if n.First != "" {
				what += " (" + n.First + ")"
			}
			if n.Packets == 0 && n.Unwatched != "" {
				what = "and it is not known whether it had used the network (" + n.Unwatched + ")"
			}
			return verdict{}, interrupted{fmt.Errorf("it was interrupted %s. It may have changed something there; run it again if that does no harm", what)}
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
	case e.Memory > 0 && p.settings.Memory == 0 && last.Memory < p.worker.Memory && (p.repeatable || !e.Network.Used()):
		return verdict{everything: true, why: fmt.Sprintf("It needed more than %s of memory, and runs again with %s.", megabytes(last.Memory), megabytes(p.worker.Memory))}, nil
	case p.keep != "" && e.Succeeded():
		return verdict{}, nil // the environment that it made is gone
	}
	return verdict{ending: e}, nil
}

// finish runs a step until there is a result.
func (t *task) finish(p plan) (*runner.Ending, error) {
	p.step.Files = slices.Clone(p.step.Files)
	var made *runner.Ending
	for {
		if made != nil && p.keep != "" && made.Succeeded() {
			return made, nil
		}
		all, err := t.c.ledger.Attempts(t.record.ID, string(p.ID))
		if err != nil {
			return nil, err
		}
		v, err := judgeAttempts(all, p)
		if err != nil || v.ending != nil {
			return v.ending, err
		}
		if v.why != "" {
			t.say("%s", v.why)
		}
		var share share
		var release func()
		a := ledger.Attempt{Task: t.record.ID, Project: t.request.Project, Name: p.name, Step: string(p.ID), Worker: p.worker.Name}
		if v.carryOn != nil {
			a = *v.carryOn
			release = p.worker.room.occupy(a.Memory)
			share.memory = a.Memory
			for i := range p.worker.Processors {
				share.processors = append(share.processors, i)
			}
		} else {
			runs, err := t.c.ledger.Measured(t.request.Project, p.name, measuredRuns)
			if err != nil {
				return nil, err
			}
			n := expect(runs, p.settings.Memory, p.settings.CPUs)
			if v.everything {
				n.memory = 0
			}
			share, release, err = p.worker.room.claim(t.ctx, n, func() { t.say("Waiting for other steps on %s.", p.worker.Name) })
			if err != nil {
				return nil, err
			}
			a.Memory = share.memory
			if a, err = t.c.ledger.NewAttempt(a); err != nil {
				release()
				return nil, err
			}
		}
		if t.record.State == api.Waiting {
			t.record.State, t.record.Started = api.Running, time.Now().UTC()
			if err := t.c.ledger.SetTask(t.record); err != nil {
				release()
				return nil, err
			}
		}
		made, err = t.attempt(p, a, share, v.again)
		release()
		if err != nil {
			return nil, err
		}
	}
}

// attempt brings one attempt to its end and records that. The ending is nil if there is no
// record of it on the worker.
func (t *task) attempt(p plan, a ledger.Attempt, s share, again []string) (*runner.Ending, error) {
	ending, err := t.carry(p, a, s, again)
	if errors.Is(context.Cause(t.ctx), errClosed) && err != nil {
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
	link, release, err := w.connected(ctx)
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
	if t.c.tidy(ctx, w, link) != nil {
		w.drop(link)
	}
}

// A result is the record of an ending, or, if there is none, what is known of the network.
type result struct {
	*runner.Ending
	lost bool
}

func (t *task) carry(p plan, a ledger.Attempt, s share, again []string) (result, error) {
	program, err := t.c.Runner(p.worker.Architecture)
	if err != nil {
		return result{lost: true}, err
	}
	sum := sha256.Sum256(program)
	c := &carrier{task: t, plan: p, attempt: a, share: s, again: again, program: program, helper: "runner-" + hex.EncodeToString(sum[:8])}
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
	switch {
	case report.Ending != nil:
		if gone {
			t.say("The end of the log is missing, because somebody removed the container.")
		}
	case !report.Delivered:
		// Somebody has removed the volume too.
		return result{&runner.Ending{Network: runner.Network{Unwatched: "nothing of the attempt is left on the worker"}}, true}, nil
	case report.Network == nil: // the command was not started
		return result{lost: true}, nil
	default:
		return result{&runner.Ending{Network: *report.Network}, true}, nil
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

// A carrier does the parts of an attempt that need the worker. Each can be repeated.
type carrier struct {
	*task
	plan    plan
	attempt ledger.Attempt
	share   share
	again   []string
	program []byte
	helper  string // the environment that has only the program
}

func (c *carrier) do(operation func(context.Context, engine.Engine) error) error {
	return c.plan.worker.do(c.ctx, c.say, operation)
}

func (c *carrier) mounts(readOnly bool) []engine.Mount {
	return append([]engine.Mount{
		{Volume: attemptName(c.attempt.ID), Path: runner.Inside.Attempt},
		{Volume: c.plan.mounts[0].Volume, Path: runner.Inside.Store, ReadOnly: readOnly},
	}, c.plan.mounts[1:]...)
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
	var path string
	if err := c.do(func(ctx context.Context, e engine.Engine) error {
		conn, err := c.talk(ctx, e, "receive", false)
		if err != nil {
			return err
		}
		defer conn.Close()
		if path, _, _, err = runner.Deliver(conn, c.plan.step, c.again, c.open); err != nil {
			_, why := io.Copy(io.Discard, conn) // what the runner says is the reason
			return errors.Join(err, why)
		}
		_, err = io.Copy(io.Discard, conn)
		return err
	}); err != nil {
		return err
	}
	if err := c.c.ledger.BeginAttempt(c.attempt.ID); err != nil {
		return err
	}
	return c.do(func(ctx context.Context, e engine.Engine) error {
		return e.Begin(ctx, engine.Attempt{
			ID: attemptName(c.attempt.ID), From: c.plan.source, Command: []string{path, "run"}, Mounts: c.mounts(true),
			Memory: c.share.memory, Processors: c.share.processors, Processes: processes, Network: !c.plan.settings.Offline,
		})
	})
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
