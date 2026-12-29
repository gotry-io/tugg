package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/client"
	"github.com/gotry-io/tugg/internal/config"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ssh"
)

const again = 2 * time.Second // between two pictures with --watch

// A picture is what tugg knows at one moment.
type picture struct {
	Workers []api.Worker `json:"workers"`
	Tasks   []api.Task   `json:"tasks,omitempty"`          // the oldest first
	Config  string       `json:"config_problem,omitempty"` // for people
	Kept    int64        `json:"kept,omitempty"`           // on the coordinator's computer
	MayKeep int64        `json:"may_keep,omitempty"`
}

// status shows the workers, their steps, and the tasks.
func (c *command) status(ctx context.Context, args []string) error { return c.show(ctx, args, true) }

func (c *command) show(ctx context.Context, args []string, tasks bool) error {
	watch, data := false, false
	for _, a := range args {
		switch a {
		case "--watch":
			watch = true
		case "--json":
			data = true
		default:
			return mistake("the options are --watch and --json, not " + a)
		}
	}
	from := c.client()
	for {
		p, err := look(ctx, from, tasks)
		if watch && ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return help(err)
		}
		var text bytes.Buffer
		if data {
			err = json.NewEncoder(&text).Encode(p)
		} else {
			p.write(&text)
		}
		if err != nil {
			return err
		}
		if watch && !data {
			fmt.Fprint(c.out, "\x1b[H\x1b[2J") // a clear screen
		}
		if _, err := text.WriteTo(c.out); err != nil || !watch {
			return err
		}
		select {
		case <-time.After(again):
		case <-ctx.Done():
			return nil
		}
	}
}

func look(ctx context.Context, from *client.Client, tasks bool) (p picture, err error) {
	config, err := from.Config(ctx)
	if err != nil {
		return p, err
	}
	p.Config, p.Kept, p.MayKeep = config.Problem, config.Kept, config.MayKeep
	if p.Workers, err = from.Workers(ctx, true); err != nil || !tasks {
		return p, err
	}
	p.Tasks, err = from.Tasks(ctx)
	slices.Reverse(p.Tasks)
	return p, err
}

func table(out io.Writer, head string) *tabwriter.Writer {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, head)
	return w
}

func (p picture) write(out io.Writer) {
	if len(p.Workers) == 0 {
		fmt.Fprintln(out, "There is no worker. Add one with: tugg worker add <address>, or this computer with: tugg worker add local")
	} else {
		writeWorkers(out, p.Workers)
	}
	if p.Kept > 0 {
		fmt.Fprintf(out, "The coordinator keeps %.1f of %.1f GB: files, outputs, logs and records.\n", gigabytes(p.Kept), gigabytes(p.MayKeep))
	}
	if p.Config != "" {
		fmt.Fprintln(out, p.Config)
	}
	if len(p.Tasks) == 0 {
		return
	}
	fmt.Fprintln(out)
	w := table(out, "TASK\tPROJECT\tCOMMAND\tSTATE\tWORKER\tTIME\tGIVEN")
	for _, t := range p.Tasks {
		took := ""
		if !t.Started.IsZero() {
			took = since(t.Started, t.Ended)
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Project, api.Title(brief(t.Command), t.In), t.State, t.Worker, took, t.Created.Local().Format("Jan 2 15:04"))
	}
	w.Flush()
	for _, t := range p.Tasks {
		if t.Waits != "" {
			fmt.Fprintf(out, "Task %d: %s\n", t.ID, t.Waits)
		}
	}
}

// writeWorkers says of each worker how much of what tugg may use is set aside for steps, how much of the
// whole machine is free, whoever uses the rest, and how much tugg keeps on its disk.
func writeWorkers(out io.Writer, all []api.Worker) {
	w := table(out, "WORKER\tRUNS\tPROCESSORS\tMEMORY\tMACHINE FREE\tKEEPS\tLABELS\tSTATE")
	steps := 0
	for _, one := range all {
		steps += len(one.Steps)
		processors, memory := 0, int64(0)
		for _, s := range one.Steps {
			processors, memory = min(processors+s.Processors, one.Processors), memory+s.Memory
		}
		free := "?"
		if l := one.Load; l.Processors > 0 {
			free = fmt.Sprintf("%.1f of %d", l.Idle, l.Processors)
			if l.Available > 0 {
				free += fmt.Sprintf(", %.1f GB", gigabytes(l.Available))
			}
		}
		keeps := fmt.Sprintf("up to %.1f GB", gigabytes(one.MayKeep)) // which is not weighed yet
		if one.Kept > 0 {
			keeps = fmt.Sprintf("%.1f of %.1f GB", gigabytes(one.Kept), gigabytes(one.MayKeep))
		}
		state := "ok"
		if !one.AwaySince.IsZero() {
			state = fmt.Sprintf("has not answered since %s: %s", one.AwaySince.Local().Format("Jan 2 15:04"), one.Problem)
		}
		fmt.Fprintf(w, "%s\t%s\t%d of %d\t%.1f of %.1f GB\t%s\t%s\t%s\t%s\n", one.Name, runs(one), processors, one.Processors,
			gigabytes(memory), gigabytes(one.Memory), free, keeps, strings.Join(append([]string{one.Architecture}, one.Labels...), " "), state)
	}
	w.Flush()
	for _, one := range all {
		for _, text := range aboutMac(one) {
			fmt.Fprintf(out, "%s: %s\n", one.Name, text)
		}
	}
	if steps == 0 {
		return
	}
	fmt.Fprintln(out)
	w = table(out, "WORKER\tTASK\tPROJECT\tCOMMAND\tTIME\tPROCESSORS\tMEMORY\tDOING")
	for _, one := range all {
		for _, s := range one.Steps {
			processors, memory := "?", "?"
			if s.Now != nil {
				processors, memory = fmt.Sprintf("%.1f", s.Now.Processors), fmt.Sprintf("%.1f", gigabytes(s.Now.Memory))
			}
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s / %d\t%s / %.1f GB\t%s\n", one.Name, s.Task, s.Project, api.Title(brief(s.Command), s.In),
				since(s.Since, time.Time{}), processors, s.Processors, memory, gigabytes(s.Memory), brief(cmp.Or(s.Doing, "running the command")))
		}
	}
	w.Flush()
	fmt.Fprintln(out, "Processors and memory: used now / set aside.")
}

// runs says what kinds of steps a worker takes.
func runs(w api.Worker) string {
	var kinds []string
	for _, one := range []struct {
		what string
		has  bool
	}{{"containers", !w.NoContainers}, {"VMs", w.Virtual}, {"macOS", len(w.Accounts) > 0}, {"macOS VMs", len(w.Macs) > 0}} {
		if one.has {
			kinds = append(kinds, one.what)
		}
	}
	return strings.Join(kinds, ", ")
}

// aboutMac says what a step finds that runs on the Mac itself, or in a machine with macOS there.
func aboutMac(w api.Worker) (all []string) {
	has := func(images []string) string {
		system, xcodes := engine.Versions(images)
		if len(xcodes) == 0 {
			return "macOS " + system + " without Xcode"
		}
		return "macOS " + system + " with Xcode " + strings.Join(xcodes, " and ")
	}
	if len(w.Accounts) > 0 {
		all = append(all, fmt.Sprintf("%s, steps at once on macOS: %d", has(w.Images), len(w.Accounts)))
	}
	if len(w.Macs) > 0 {
		all = append(all, strings.TrimSpace(has(w.Macs)+" in VMs, for commands that change it. "+w.Note))
	}
	return all
}

// since says how long something took, or takes, if it has not ended.
func since(began, ended time.Time) string {
	if ended.IsZero() {
		return time.Since(began).Round(time.Second).String()
	}
	return ended.Sub(began).Round(time.Second / 10).String()
}

func brief(text string) string {
	const most = 50
	text = strings.Join(strings.Fields(text), " ")
	if letters := []rune(text); len(letters) > most {
		return string(letters[:most-3]) + "..."
	}
	return text
}

func gigabytes(n int64) float64 { return float64(n) / (1 << 30) }

func (c *command) worker(ctx context.Context, args []string) error {
	const how = `tugg worker list, or
  tugg worker add <address> [--name <name>] [--macos [4]] [--macos-machine], or
  tugg worker remove <name> [--lost]`
	if len(args) == 0 {
		return mistake(how)
	}
	from := c.client()
	rest := args[1:]
	switch args[0] {
	case "list":
		return c.show(ctx, rest, false)
	case "add":
		w, err := newWorker(rest)
		if err != nil {
			return err
		}
		if w.Address == "" {
			return mistake("which machine?\n  " + how)
		}
		before, err := from.Workers(ctx, false)
		if err != nil {
			return help(err)
		}
		if w.Name == "" { // the one that it has already
			w.Name = ssh.Host(w.Address)
			if i := slices.IndexFunc(before, func(one api.Worker) bool { return one.Address == w.Address }); i >= 0 {
				w.Name = before[i].Name
			}
		}
		add := func() (added api.Worker, err error) {
			if w.accounts > 0 {
				if w.Accounts, err = c.accounts(ctx, w.Address, w.accounts); err != nil {
					return added, err
				}
			}
			if w.Macs {
				if err := c.macs(ctx, w.Address, w.agreed); err != nil {
					return added, err
				}
			}
			return from.AddWorker(ctx, w.NewWorker)
		}
		added, err := add()
		if errors.As(err, new(api.Asks)) && isatty.IsTerminal(os.Stdin.Fd()) {
			c.say("%v", err)
			if yes, problem := c.introduce(ctx, w.Address); problem != nil {
				return problem
			} else if !yes {
				return exit(unfinished)
			}
			if added, err = add(); errors.As(err, new(api.Asks)) {
				return fmt.Errorf("%w\nYour key is there now, and ssh still asks. If the key has a passphrase, give it to the agent of ssh with: ssh-add", err)
			}
		}
		if err != nil {
			return help(err)
		}
		writeWorkers(c.out, []api.Worker{added})
		if i := slices.IndexFunc(before, func(one api.Worker) bool { return one.Name == added.Name }); i >= 0 {
			if all := changes(before[i], added); len(all) > 0 {
				fmt.Fprintf(c.out, "%s was a worker already. Changed: %s.\n", added.Name, strings.Join(all, ", "))
			} else {
				fmt.Fprintf(c.out, "%s was a worker already, and nothing has changed.\n", added.Name)
			}
		} else {
			fmt.Fprintf(c.out, "How much of it tugg may use can be changed in %s\n", filepath.Join(c.dir, config.FileName))
		}
		return nil
	case "remove":
		at := slices.Index(rest, "--lost")
		if at >= 0 {
			rest = slices.Delete(rest, at, at+1)
		}
		if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
			return mistake("which worker?\n  " + how)
		}
		workers, err := from.Workers(ctx, false)
		if err != nil {
			return help(err)
		}
		if err := from.RemoveWorker(ctx, rest[0], at >= 0); err != nil {
			return help(err)
		}
		if at >= 0 {
			c.say("%s is not a worker any more. What tugg has placed there is still on it. If it comes back, add it and remove it again.", rest[0])
			return nil
		}
		c.say("Everything of tugg on %s is removed.", rest[0])
		for _, w := range workers {
			if w.Name == rest[0] {
				c.stay(w)
			}
		}
		return nil
	}
	return mistake(how)
}

// introduce has ssh-copy-id put the user's key on a machine that asks for a password. The
// coordinator connects by itself, also at night, and cannot answer.
func (c *command) introduce(ctx context.Context, address string) (bool, error) {
	copying, err := ssh.Introduce(ctx, address)
	if err != nil {
		return false, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	steps := []*exec.Cmd{copying}
	fmt.Fprintf(c.out, "tugg connects by itself and cannot answer ssh. You can answer it once now, and have your public key\nplaced on the machine, so that it asks no more. tugg does not see your password. This runs:\n")
	keys, err := filepath.Glob(filepath.Join(home, ".ssh", "id*.pub"))
	if err != nil {
		return false, err
	}
	if len(keys) == 0 && exec.CommandContext(ctx, "ssh-add", "-L").Run() != nil {
		key := filepath.Join(home, ".ssh", "id_ed25519")
		if exists(key) { // ssh-keygen would offer to overwrite it
			return false, fmt.Errorf("you have the key %s without the public part, which belongs on the machine. Make that with: ssh-keygen -y -f %s > %s.pub", key, key, key)
		}
		steps = append([]*exec.Cmd{exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key)}, steps...)
		fmt.Fprintf(c.out, "  ssh-keygen, which makes the key %s, because you have none. It gets no passphrase\n", key)
	}
	fmt.Fprintf(c.out, "  %s\n", strings.Join(copying.Args, " "))
	if yes, err := c.agreed(nil); err != nil || !yes {
		return false, err
	}
	for _, one := range steps {
		one.Stdin, one.Stdout, one.Stderr = os.Stdin, c.out, c.err
		if err := one.Run(); err != nil {
			return false, fmt.Errorf("%s: %w", one.Args[0], err)
		}
	}
	return true, nil
}

// changes says what is different about a worker that was added again.
func changes(before, now api.Worker) (all []string) {
	for _, one := range []struct {
		what string
		of   func(api.Worker) string
	}{
		{"what it runs", runs},
		{"processors", func(w api.Worker) string { return strconv.Itoa(w.Processors) }},
		{"memory", func(w api.Worker) string { return fmt.Sprintf("%.1f GB", gigabytes(w.Memory)) }},
		{"steps at once on macOS", func(w api.Worker) string { return strconv.Itoa(len(w.Accounts)) }},
	} {
		if was, is := one.of(before), one.of(now); was != is {
			all = append(all, fmt.Sprintf("%s from %s to %s", one.what, was, is))
		}
	}
	return all
}

// An addition is what tugg worker add is given.
type addition struct {
	api.NewWorker
	accounts int  // for macOS, that the worker is to have
	agreed   bool // to preparing macOS for machines there
}

func newWorker(args []string) (w addition, err error) {
	for len(args) > 0 {
		one := args[0]
		args = args[1:]
		if !strings.HasPrefix(one, "-") {
			if w.Address != "" {
				return w, mistake("one machine at a time, not " + w.Address + " and " + one)
			}
			w.Address = one
			continue
		}
		if one == "--macos-machine" {
			w.Macs = true
			continue
		}
		if one == "--yes" {
			w.agreed = true
			continue
		}
		name, value, ok := strings.Cut(one, "=")
		if name == "--macos" && !ok && (len(args) == 0 || strings.Trim(args[0], "0123456789") != "") {
			w.accounts = usualAccounts
			continue
		}
		if !ok {
			if len(args) == 0 {
				return w, mistake(name + " needs a value")
			}
			value, args = args[0], args[1:]
		}
		switch name {
		case "--name":
			w.Name = value
		case "--macos":
			if w.accounts, err = strconv.Atoi(value); err != nil || w.accounts < 1 || w.accounts > mostAccounts {
				return w, mistake(fmt.Sprintf("--macos is the number of steps that run on macOS at once, from 1 to %d, not %s", mostAccounts, value))
			}
		default:
			return w, mistake("the options are --name, --macos, --macos-machine and --yes, not " + name + ". How much tugg may use there, and the worker's labels, are in ~/.tugg/" + config.FileName)
		}
	}
	if w.agreed && !w.Macs {
		return w, mistake("--yes agrees to what --macos-machine does; nothing else asks for it")
	}
	return w, nil
}
