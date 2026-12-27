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
	"text/tabwriter"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/client"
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
func (c *command) task(ctx context.Context, args []string, refresh bool) error {
	given := time.Now() // before the files are read: what changes later is newer than the outputs
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	p, err := project.Find(here)
	if err != nil {
		return err
	}
	r, err := request(p, here, args)
	if err != nil {
		return err
	}
	r.Refresh = refresh
	coordinator := c.client()
	t, err := coordinator.Submit(ctx, p.Root, r)
	if err != nil {
		return help(err)
	}
	c.say("task %d: %s", t.ID, t.Command)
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
			c.say("%s succeeded%s. These files were changed here since the command was given, and stay as they are:\n  %s", end.Command, where(end), strings.Join(kept, "\n  "))
			c.say("The task has its own ones. Fetch them with: tugg fetch %d <new directory>", end.ID)
			return exit(unfinished) // who goes on with these files would not have the task's
		}
	}
	return c.conclude(end)
}

func request(p *project.Project, here string, args []string) (api.Request, error) {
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
	name := strings.Join(args, " ")
	settings := p.Commands[strings.Join(strings.Fields(name), " ")]
	r := api.Request{
		Project: root, Name: filepath.Base(root), Command: name,
		Environment: api.Environment{Image: p.Environment.Image},
		Settings: api.Settings{
			Memory: int64(settings.Memory), CPUs: settings.CPUs, Repeatable: settings.Repeatable,
			Offline: settings.Network != nil && !*settings.Network,
		},
		Step: runner.Step{
			Command: args, Dir: filepath.ToSlash(dir), Files: files, Outputs: settings.Outputs, Caches: p.Environment.Caches,
			Git: settings.Git == nil || *settings.Git, TimeLimit: api.UsualTime, LogLimit: api.UsualLog, KeepFree: api.UsualKeepFree,
		},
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
	where := where(t)
	switch t.State {
	case api.Succeeded:
		c.say("%s succeeded%s%s.", t.Command, where, took)
		return nil
	case api.Failed:
		c.say("%s failed%s%s: %s.", t.Command, where, took, t.Reason)
		// A command can end with 0 although it failed, for example when a part of it ran out
		// of memory.
		return exit(max(1, t.Exit))
	case api.Unable:
		c.say("%s could not be run%s: %s.", t.Command, where, t.Reason)
	case api.Interrupted:
		c.say("How %s ended is not known: %s.", t.Command, t.Reason)
	default:
		c.say("%s: %s.", t.Command, t.Reason)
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

func (c *command) status(ctx context.Context) error {
	from := c.client()
	workers, err := from.Workers(ctx)
	if err != nil {
		return help(err)
	}
	tasks, err := from.Tasks(ctx)
	if err != nil {
		return help(err)
	}
	c.workers(workers)
	if len(tasks) == 0 {
		return nil
	}
	fmt.Fprintln(c.out)
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TASK\tPROJECT\tCOMMAND\tSTATE\tTIME\tSTARTED")
	slices.Reverse(tasks)
	for _, t := range tasks {
		took, started := "", ""
		if !t.Started.IsZero() {
			end := t.Ended
			if end.IsZero() {
				end = time.Now()
			}
			took = end.Sub(t.Started).Round(time.Second / 10).String()
			started = t.Started.Local().Format("Jan 2 15:04")
		}
		command := t.Command
		if len(command) > 50 {
			command = command[:47] + "..."
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Project, command, t.State, took, started)
	}
	return w.Flush()
}

func (c *command) workers(all []api.Worker) {
	if len(all) == 0 {
		fmt.Fprintln(c.out, "There is no worker. Add one with: tugg worker add <machine>")
		return
	}
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "WORKER\tPROCESSORS\tMEMORY\tRUNNING\tSTATE")
	for _, one := range all {
		state := "ok"
		if !one.AwaySince.IsZero() {
			state = fmt.Sprintf("has not answered since %s: %s", one.AwaySince.Local().Format("Jan 2 15:04"), one.Problem)
		}
		fmt.Fprintf(w, "%s\t%d of %d\t%.1f of %.1f GB\t%d\t%s\n", one.Name, one.Processors, one.HasProcessors, gigabytes(one.Memory), gigabytes(one.HasMemory), one.Running, state)
	}
	w.Flush()
}

func gigabytes(n int64) float64 { return float64(n) / (1 << 30) }

func (c *command) worker(ctx context.Context, args []string) error {
	const how = "tugg worker add <machine> [--memory 8GB] [--cpus 6], tugg worker list, or tugg worker remove <machine>"
	if len(args) == 0 {
		return mistake(how)
	}
	from := c.client()
	switch args[0] {
	case "list":
		all, err := from.Workers(ctx)
		if err != nil {
			return help(err)
		}
		c.workers(all)
		return nil
	case "add":
		w := api.Worker{}
		for rest := args[1:]; len(rest) > 0; {
			switch {
			case rest[0] == "--memory" && len(rest) > 1:
				var size project.Size
				if err := size.UnmarshalText([]byte(rest[1])); err != nil {
					return err
				}
				w.Memory, rest = int64(size), rest[2:]
			case rest[0] == "--cpus" && len(rest) > 1:
				n, err := strconv.Atoi(rest[1])
				if err != nil || n < 1 {
					return mistake(rest[1] + " is not a number of processors")
				}
				w.Processors, rest = n, rest[2:]
			case w.Name == "" && !strings.HasPrefix(rest[0], "-"):
				w.Name, rest = rest[0], rest[1:]
			default:
				return mistake(how)
			}
		}
		if w.Name == "" {
			return mistake(how)
		}
		added, err := from.AddWorker(ctx, w)
		if err != nil {
			return help(err)
		}
		c.workers([]api.Worker{added})
		return nil
	case "remove":
		if len(args) != 2 {
			return mistake(how)
		}
		if err := from.RemoveWorker(ctx, args[1]); err != nil {
			return help(err)
		}
		c.say("Everything of tugg on %s is removed.", args[1])
		return nil
	}
	return mistake(how)
}
