// Command tugg runs a project's commands on the machines its user owns.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
)

// version is set by a release.
var version = ""

// unfinished is the exit code for a task that tugg could not finish, which says nothing about
// the command.
const unfinished = 125

const usage = `tugg runs a command of your project on a machine that has room for it.

  tugg make check             run a command of the project
  tugg run -- <command>       the same, for a command with the name of one below
  tugg init                   write a tugg.toml with what tugg finds out about the project;
                              with --local, one in .git that only you have
  tugg status                 the workers, what runs on them, what waits and why
  tugg log <task>             what a task has written, followed while it runs
  tugg fetch <task> <dir>     bring its outputs into a new directory
  tugg cancel <task>          end a task
  tugg worker add <address>   use a machine: a name that ssh knows, [user@]host[:port], or "local";
                              with --macos, a Mac also runs commands on its own system;
                              with --macos-machine, also those that change macOS, in VMs
  tugg worker list            the workers and what runs on them
  tugg worker remove <name>   remove everything of tugg from it
  tugg upgrade                get the latest version of tugg, and start the coordinator with it
  tugg setup                  set up the coordinator on this computer, or do that again
  tugg uninstall              remove everything of tugg, here and from all workers
  tugg coordinator            run the coordinator in this terminal

How much of each machine tugg may use is in ~/.tugg/config.toml, if it is not the usual part.
tugg finds out from the project's files which languages and packages it needs. A tugg.toml
with an image and what is installed on it counts instead. One with system = "macos" has the
commands run on a Mac, as those of a project in Swift do anyway.
Before a command: --on <label> takes only workers with this name, label or architecture;
--in <name> takes another environment of the project, which tugg.toml describes under
[environments.<name>]; --refresh-image looks up again what the image's tag stands for.
With status and worker list: --watch goes on, --json prints data.
`

// An exit ends the program with a code. Its text has been said already.
type exit int

func (e exit) Error() string { return fmt.Sprintf("exit code %d", int(e)) }

// A mistake is in how tugg was called.
type mistake string

func (m mistake) Error() string { return string(m) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	var code exit
	switch {
	case err == nil:
	case errors.As(err, &code):
		os.Exit(int(code))
	default:
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(unfinished)
	}
}

// home is where the coordinator of this user keeps everything.
func home() (string, error) {
	if dir := os.Getenv("TUGG_DIR"); dir != "" {
		return filepath.Abs(dir)
	}
	dir, err := os.UserHomeDir()
	return filepath.Join(dir, ".tugg"), err
}

// Options come before a command.
type options struct {
	on      labels
	in      string
	refresh bool
	version bool
}

// Labels can be given several times, or with commas between them.
type labels []string

func (l *labels) String() string { return strings.Join(*l, ",") }

func (l *labels) Set(text string) error {
	*l = append(*l, strings.Split(text, ",")...)
	return nil
}

// parse reads the options and returns what follows them.
func (o *options) parse(args []string) ([]string, error) {
	flags := flag.NewFlagSet("tugg", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Var(&o.on, "on", "")
	flags.StringVar(&o.in, "in", "", "")
	flags.BoolVar(&o.refresh, "refresh-image", false, "")
	flags.BoolVar(&o.version, "version", false, "")
	err := flags.Parse(args)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		err = mistake(err.Error() + "; see tugg --help")
	}
	return flags.Args(), err
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	var o options
	args, err := o.parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, usage)
		return nil
	} else if err != nil {
		return err
	}
	if o.version {
		fmt.Fprintln(out, "tugg", versionText())
		return nil
	}
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return exit(unfinished)
	}
	dir, err := home()
	if err != nil {
		return err
	}
	c := &command{dir: dir, out: out, err: errOut}
	rest := args[1:]
	switch args[0] {
	case "help":
		fmt.Fprint(out, usage)
		return nil
	case "run":
		if rest, err = o.parse(rest); err != nil {
			return err
		}
		if len(rest) == 0 {
			return mistake("which command? For example: tugg run -- make check")
		}
		return c.task(ctx, rest, o)
	case "init":
		return c.init(rest)
	case "status":
		return c.status(ctx, rest)
	case "log":
		return c.log(ctx, rest)
	case "fetch":
		return c.fetch(ctx, rest)
	case "cancel":
		return c.cancel(ctx, rest)
	case "worker":
		return c.worker(ctx, rest)
	case "coordinator":
		return c.coordinator(ctx)
	case "setup":
		return c.setup(ctx, rest)
	case "upgrade":
		return c.upgrade(ctx, rest)
	case "uninstall":
		return c.uninstall(ctx, rest)
	case "why", "check-steps":
		return mistake("tugg " + args[0] + " is planned and does not exist yet; for a command of the project with this name: tugg run -- " + strings.Join(args, " "))
	}
	return c.task(ctx, args, o)
}

func versionText() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return "built from " + s.Value[:min(12, len(s.Value))]
		}
	}
	return info.Main.Version
}
