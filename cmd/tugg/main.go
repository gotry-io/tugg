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
  tugg status                 what runs and what has ended
  tugg log <task>             what a task has written, followed while it runs
  tugg fetch <task> <dir>     bring its outputs into a new directory
  tugg cancel <task>          end a task
  tugg worker add <machine>   use a machine that ssh knows, or "local" for this one
  tugg worker list
  tugg worker remove <machine>
  tugg setup                  start the coordinator with this computer
  tugg uninstall              remove what setup has placed
  tugg coordinator            run the coordinator in this terminal

A project has a tugg.toml that names its image and what is installed on it.
Before a command: --refresh-image looks up again what the image's tag stands for.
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

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("tugg", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	refresh := flags.Bool("refresh-image", false, "")
	showVersion := flags.Bool("version", false, "")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, usage)
		return nil
	} else if err != nil {
		return mistake(err.Error() + "; see tugg --help")
	}
	args = flags.Args()
	if *showVersion {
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
		if len(rest) > 0 && (rest[0] == "--refresh-image" || rest[0] == "-refresh-image") {
			*refresh, rest = true, rest[1:]
		}
		if len(rest) > 0 && rest[0] == "--" {
			rest = rest[1:]
		}
		if len(rest) == 0 {
			return mistake("which command? For example: tugg run -- make check")
		}
		return c.task(ctx, rest, *refresh)
	case "status":
		return c.status(ctx)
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
	case "uninstall":
		return c.uninstall(ctx, rest)
	case "why", "check-steps":
		return mistake("tugg " + args[0] + " is planned and does not exist yet; for a command of the project with this name: tugg run -- " + strings.Join(args, " "))
	}
	return c.task(ctx, args, *refresh)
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
