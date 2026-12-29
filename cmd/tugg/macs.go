package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mattn/go-isatty"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine/mac"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/payload"
	"github.com/gotry-io/tugg/internal/ssh"
)

// A macHost is a Mac that starts machines with macOS, under the account of its owner.
type macHost struct {
	*mac.Engine
	load func(context.Context) (load.Load, error)
}

// Load says how busy the Mac is.
func (h macHost) Load(ctx context.Context) (load.Load, error) { return h.load(ctx) }

func connectMacs(ctx context.Context, installation, dir, address string) (h macHost, err error) {
	program, err := payload.Virtual()
	if err != nil {
		return h, err
	}
	shell, end := func(ctx context.Context, script string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}, func() {}
	h.load = load.Here
	if address != api.Local {
		link, err := ssh.Connect(ctx, address, ssh.Route{}, load.MacScript, dir)
		if err != nil {
			return h, err
		}
		shell, end = link.Command, link.Close
		h.load = func(ctx context.Context) (load.Load, error) {
			line, err := link.Ask(ctx)
			return load.Parse(line), err
		}
	}
	if h.Engine, err = mac.Machines(installation, shell, program, func() error { end(); return nil }); err != nil {
		end()
	}
	return h, err
}

// macs makes sure that a Mac has the newest macOS for machines, after the person at the terminal has agreed
// (docs/design/macos-machines.md). It works from here, because it takes long and nobody else needs it.
func (c *command) macs(ctx context.Context, address string, agreed bool) error {
	if address != api.Local {
		system, err := ssh.Script(ctx, address, "uname -sm")
		switch {
		case err != nil && ssh.Asks(err):
			return api.Asks{Reason: err}
		case err != nil:
			return err
		case strings.TrimSpace(system) != "Darwin arm64":
			return fmt.Errorf("%s is no Mac with Apple silicon, so it cannot start machines with macOS", ssh.Host(address))
		}
	}
	name, err := installation(filepath.Join(c.dir, "installation"))
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "tugg")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	e, err := connectMacs(ctx, name, dir, address)
	if err != nil {
		return err
	}
	defer e.Close()
	p, err := e.Look(ctx)
	if err != nil {
		return err
	}
	at := address
	if address != api.Local {
		at = ssh.Host(address)
	}
	if p.Needs == 0 {
		c.say("macOS %s is ready for machines on %s, and Apple offers no newer one.", p.Has, at)
		return nil
	}
	fmt.Fprint(c.out, plans(p, at))
	if p.Free < p.Needs {
		return fmt.Errorf("%.0f GB are free on %s, and it needs %.0f", gigabytes(p.Free), at, gigabytes(p.Needs))
	}
	if !agreed {
		if yes, err := c.agreed(nil); err != nil {
			return err
		} else if !yes {
			return exit(unfinished)
		}
	}
	terminal := false
	if f, ok := c.out.(*os.File); ok {
		terminal = isatty.IsTerminal(f.Fd())
	}
	show := teller(terminal, func(text string) { fmt.Fprint(c.out, text) })
	err = e.Prepare(ctx, show)
	show(site.News{})
	if err != nil {
		folder := fmt.Sprintf(".tugg/%s%s", name, site.Machines)
		return fmt.Errorf("macOS could not be prepared on %s: %w\nThe same command goes on with what has come from Apple. To delete that instead, give this on the Mac: rm -r ~/%s", at, err, folder)
	}
	return nil
}

// plans says what is about to happen on a Mac.
func plans(p site.Preparation, at string) string {
	if p.Fetch == 0 && p.Has == p.Newest {
		return fmt.Sprintf("The macOS for machines on %s could not be made smaller: %s\ntugg tries that again. It takes a few minutes.\n", at, p.Lacks)
	}
	text := fmt.Sprintf("Commands that change macOS get a virtual machine with a macOS of their own on %s. tugg prepares it now.\n", at)
	if p.Has != "" {
		text = fmt.Sprintf("The macOS for machines on %s is %s, and Apple offers %s. tugg replaces it now.\n", at, p.Has, p.Newest)
	}
	from := "It has come from Apple already"
	if p.Fetch > 0 {
		from = fmt.Sprintf("It fetches %.0f GB from Apple", gigabytes(p.Fetch))
	}
	return text + fmt.Sprintf(`  macOS %s. %s, and tugg installs it and turns off what no command needs.
  That takes about 10 minutes and the time for fetching, and nobody has to be there. The Mac has to stay on.
  It needs %.0f GB of its disk meanwhile, and about 30 afterwards. %.0f GB are free.
  Nothing else on the Mac is changed. tugg worker remove deletes all of it.
`, p.Newest, from, gigabytes(p.Needs), gigabytes(p.Free))
}

// teller shows news. On a terminal, passing ones are written over. Elsewhere they are left out.
func teller(terminal bool, write func(string)) func(site.News) {
	const clean = "\r\x1b[K"
	return func(n site.News) {
		switch {
		case n.Passing && terminal:
			write(clean + n.Text)
		case n.Passing || n.Text == "" && !terminal:
		case n.Text == "":
			write(clean)
		case terminal:
			write(clean + n.Text + "\n")
		default:
			write(n.Text + "\n")
		}
	}
}
