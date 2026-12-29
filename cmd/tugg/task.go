package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/client"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/project"
	"github.com/gotry-io/tugg/internal/runner"
)

type command struct {
	dir string
	out io.Writer
	err io.Writer
}

func (c *command) socket() string { return filepath.Join(c.dir, "socket") }

func (c *command) client() *client.Client {
	return client.New(c.socket(), func() { c.say("The coordinator has stopped. Waiting for it to be back; what runs on workers goes on.") })
}

func (c *command) say(format string, a ...any) {
	fmt.Fprintf(c.err, "tugg: "+format+"\n", a...)
}

// help adds what to do about it.
func help(err error) error {
	if errors.Is(err, client.ErrAway) {
		return fmt.Errorf("%w. Start it for good with: tugg setup, or in a terminal of its own with: tugg coordinator", err)
	}
	return err
}

// task runs a command of the project that the current directory belongs to.
func (c *command) task(ctx context.Context, args []string, o options) error {
	given := time.Now() // before the files are read: what changes later is newer than the outputs
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	p, err := project.Find(here)
	if err != nil {
		return err
	}
	if err := p.Enter(o.in, args); err != nil {
		return err
	}
	if p.Unused != "" {
		c.say("Your %s counts, and not %s.", p.File, p.Unused)
	}
	recognized := !p.Environment.Known() && p.In == ""
	r, err := c.request(p, here, args)
	if err != nil {
		return err
	}
	r.Refresh = o.refresh
	if len(o.on) > 0 {
		r.Settings.On = o.on
	}
	coordinator := c.client()
	t, err := coordinator.Submit(ctx, p.Root, r)
	if err != nil {
		return help(err)
	}
	c.say("task %d: %s", t.ID, api.Title(t.Command, t.In))
	end, err := c.watch(ctx, coordinator, t.ID)
	if err != nil {
		return err
	}
	if len(end.Outputs) > 0 {
		kept, err := coordinator.Fetch(ctx, p.Root, end.Outputs, given)
		if err != nil {
			return fmt.Errorf("the task succeeded, and its outputs cannot be brought back: %w. Fetch them with: tugg fetch %d <new directory>", err, end.ID)
		}
		c.say("Files brought back: %d.", len(end.Outputs)-len(kept))
		if len(kept) > 0 {
			c.say("%s succeeded%s. These files were changed here since the command was given, and stay as they are:\n  %s", api.Title(end.Command, end.In), where(end), strings.Join(kept, "\n  "))
			c.say("The task has its own ones. Fetch them with: tugg fetch %d <new directory>", end.ID)
			return exit(unfinished) // who goes on with these files would not have the task's
		}
	}
	err = c.conclude(end)
	if recognized && end.State == api.Unable {
		c.say("The environment is the one that tugg found in the project's files. tugg init writes it into a tugg.toml, where you can change it; tugg init --local, into one that only you have.")
	}
	return err
}

func (c *command) request(p *project.Project, here string, args []string) (api.Request, error) {
	// The current directory may be given through a link.
	root, err := filepath.EvalSymlinks(p.Root)
	if err != nil {
		return api.Request{}, err
	}
	here, err = filepath.EvalSymlinks(here)
	if err != nil {
		return api.Request{}, err
	}
	dir, err := filepath.Rel(root, here)
	if err != nil {
		return api.Request{}, err
	}
	if dir == "." {
		dir = ""
	}
	files, err := p.Files()
	if err != nil {
		return api.Request{}, err
	}
	if !p.Environment.Known() {
		said, err := p.Recognize(files)
		if err != nil {
			return api.Request{}, err
		}
		if p.In == "" {
			said += " To change that, let tugg init write it into a tugg.toml."
		}
		c.say("%s", said)
	}
	identity, err := p.Identity()
	if err != nil {
		return api.Request{}, err
	}
	name := strings.Join(args, " ")
	settings := p.Command(args)
	r := api.Request{
		Project: identity, Name: filepath.Base(root), Command: name,
		Environment: api.Environment{Name: p.In, Image: p.Environment.Image, Shared: p.Environment.Shared},
		Settings: api.Settings{
			Memory: int64(settings.Memory), CPUs: settings.CPUs, Repeatable: settings.Repeatable,
			Offline: settings.Network != nil && !*settings.Network, On: p.On,
		},
		Step: runner.Step{
			Command: args, Dir: filepath.ToSlash(dir), Files: files, Outputs: settings.Outputs, Caches: slices.Concat(p.Environment.Shared, p.Environment.Caches),
			Containers: p.Environment.Containers,
			Git:        settings.Git == nil || *settings.Git, TimeLimit: api.UsualTime, LogLimit: api.UsualLog, KeepFree: api.UsualKeepFree,
		},
	}
	if settings.On != nil {
		r.Settings.On = settings.On
	}
	if e := p.Environment; e.OnMac() {
		r.Environment.System, r.Environment.Image, r.Step.Outside = engine.MacOS, engine.MacOS, e.Outside
		switch e.Xcode {
		case "":
		case project.NewestXcode:
			r.Environment.Image = engine.AnyXcode
		default:
			r.Environment.Image = "xcode:" + e.Xcode
		}
		if e.ChangesSystem {
			r.Environment.System = engine.MacOSMachine
			if e.Protected {
				r.Environment.Image += "," + engine.Protected
			}
		} else {
			// Nobody sees there whether a step uses the network, so it has none unless it asks for it.
			r.Settings.Offline = settings.Network == nil || !*settings.Network
		}
	}
	if settings.Run != "" {
		r.Step.Command = []string{"sh", "-c", settings.Run}
	}
	if settings.Timeout > 0 {
		r.Step.TimeLimit = time.Duration(settings.Timeout)
	}
	if settings.Inputs != nil {
		if r.Step.Files, err = project.Select(files, settings.Inputs); err != nil {
			return r, fmt.Errorf("the inputs of %q: %w", name, err)
		}
	}
	for _, in := range p.Environment.Install {
		one := api.Install{Run: in.Run}
		if one.Files, err = project.Select(files, in.Files); err != nil {
			return r, fmt.Errorf("the files of the install command %q: %w", in.Run, err)
		}
		r.Environment.Install = append(r.Environment.Install, one)
	}
	return r, nil
}

// watch shows a task until it has ended.
func (c *command) watch(ctx context.Context, from *client.Client, task int64) (api.Task, error) {
	end, err := from.Watch(ctx, task, func(e api.Event) error {
		var err error
		switch e.Kind {
		case api.EventOutput:
			_, err = c.out.Write(e.Text)
		case api.EventError:
			_, err = c.err.Write(e.Text)
		case api.EventNote:
			c.say("%s", e.Text)
		}
		return err
	})
	if ctx.Err() != nil {
		c.say("task %d goes on. See it with: tugg log %d. End it with: tugg cancel %d", task, task, task)
		return end, exit(130)
	}
	return end, help(err)
}

func where(t api.Task) string {
	if t.Worker == "" {
		return ""
	}
	return " on " + t.Worker
}

// conclude says how a task has ended, and ends this program in the same way.
func (c *command) conclude(t api.Task) error {
	took := ""
	if !t.Started.IsZero() {
		took = " after " + t.Ended.Sub(t.Started).Round(time.Second/10).String()
	}
	where, command := where(t), api.Title(t.Command, t.In)
	switch t.State {
	case api.Succeeded:
		c.say("%s succeeded%s%s.", command, where, took)
		return nil
	case api.Failed:
		c.say("%s failed%s%s: %s.", command, where, took, t.Reason)
		// A command can end with 0 although it failed, for example when a part of it ran out
		// of memory.
		return exit(max(1, t.Exit))
	case api.Unable:
		c.say("%s could not be run%s: %s.", command, where, t.Reason)
	case api.Interrupted:
		c.say("How %s ended is not known: %s.", command, t.Reason)
	default:
		c.say("%s: %s.", command, t.Reason)
	}
	return exit(unfinished)
}

func number(args []string, usage string) (int64, error) {
	if len(args) == 1 {
		if id, err := strconv.ParseInt(args[0], 10, 64); err == nil {
			return id, nil
		}
	}
	return 0, mistake("which task? " + usage + "; tugg status shows the numbers")
}

func (c *command) log(ctx context.Context, args []string) error {
	id, err := number(args, "For example: tugg log 12")
	if err != nil {
		return err
	}
	end, err := c.watch(ctx, c.client(), id)
	if err != nil {
		return err
	}
	return c.conclude(end)
}

// fetch writes the outputs of a task into a new directory, where nothing can be in their way.
func (c *command) fetch(ctx context.Context, args []string) error {
	const how = "For example: tugg fetch 12 results"
	if len(args) != 2 {
		return mistake("which task, and into which new directory? " + how)
	}
	id, err := number(args[:1], how)
	if err != nil {
		return err
	}
	from := c.client()
	t, err := from.Task(ctx, id)
	if err != nil {
		return help(err)
	}
	if len(t.Outputs) == 0 {
		return fmt.Errorf("task %d has no outputs; it is %s", id, t.State)
	}
	if err := os.Mkdir(args[1], 0o755); err != nil {
		return err
	}
	if _, err := from.Fetch(ctx, args[1], t.Outputs, time.Now()); err != nil {
		return err
	}
	c.say("Files brought back: %d.", len(t.Outputs))
	return nil
}

func (c *command) cancel(ctx context.Context, args []string) error {
	id, err := number(args, "For example: tugg cancel 12")
	if err != nil {
		return err
	}
	return help(c.client().Cancel(ctx, id))
}
