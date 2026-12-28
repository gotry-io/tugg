package main

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/client"
)

// A service has the coordinator started when its user logs in.
type service struct {
	file    string
	content string
	start   [][]string
	stop    [][]string
	log     string // the command that shows what the coordinator says
}

func (c *command) service() (service, error) {
	program, err := os.Executable()
	if err != nil {
		return service{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return service{}, err
	}
	switch runtime.GOOS {
	case "darwin":
		const name = "io.gotry.tugg"
		domain := "gui/" + strconv.Itoa(os.Getuid())
		var path, log strings.Builder
		if err := errors.Join(xml.EscapeText(&path, []byte(program)), xml.EscapeText(&log, []byte(filepath.Join(c.dir, "coordinator.log")))); err != nil {
			return service{}, err
		}
		file := filepath.Join(home, "Library", "LaunchAgents", name+".plist")
		return service{file: file, content: `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>` + name + `</string>
	<key>ProgramArguments</key><array><string>` + path.String() + `</string><string>coordinator</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardErrorPath</key><string>` + log.String() + `</string>
</dict>
</plist>
`,
			start: [][]string{{"launchctl", "bootstrap", domain, file}},
			stop:  [][]string{{"launchctl", "bootout", domain + "/" + name}},
			log:   "cat " + filepath.Join(c.dir, "coordinator.log"),
		}, nil
	case "linux":
		if strings.ContainsAny(program, " \"\\%\n") {
			return service{}, fmt.Errorf("the path of tugg must not contain spaces or special characters: %s", program)
		}
		return service{file: filepath.Join(home, ".config", "systemd", "user", "tugg.service"), content: `[Unit]
Description=tugg coordinator

[Service]
ExecStart=` + program + ` coordinator
Restart=always
RestartSec=2

[Install]
WantedBy=default.target
`,
			start: [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "--now", "tugg.service"}},
			stop:  [][]string{{"systemctl", "--user", "disable", "--now", "tugg.service"}},
			log:   "journalctl --user --unit tugg",
		}, nil
	}
	return service{}, fmt.Errorf("tugg cannot set up a service on %s; use: tugg coordinator", runtime.GOOS)
}

func (c *command) agreed(args []string) (bool, error) {
	if len(args) == 1 && args[0] == "--yes" {
		return true, nil
	}
	if len(args) > 0 {
		return false, mistake("the only option is --yes")
	}
	return c.agreedTo("")
}

// agreedTo asks the person at the terminal. If there is a script, they can have a look at it first.
func (c *command) agreedTo(script string) (bool, error) {
	question := "Go on? [y/N] "
	if script != "" {
		question = "Go on? [y/N, or s to see the script] "
	}
	answers := bufio.NewReader(os.Stdin)
	for {
		fmt.Fprint(c.out, question)
		answer, err := answers.ReadString('\n')
		if err != nil {
			fmt.Fprintln(c.out)
			return false, errors.New("nobody is there to answer, so nothing was done; --yes agrees beforehand")
		}
		answer = strings.ToLower(strings.TrimSpace(answer))
		if answer != "s" || script == "" {
			return answer == "y" || answer == "yes", nil
		}
		fmt.Fprintf(c.out, "\n%s\n", script)
	}
}

func all(ctx context.Context, commands [][]string) error {
	for _, one := range commands {
		if text, err := exec.CommandContext(ctx, one[0], one[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", strings.Join(one, " "), err, strings.TrimSpace(string(text)))
		}
	}
	return nil
}

// answers waits until the coordinator answers, or until it does not.
func (c *command) answers(ctx context.Context, want bool, patience time.Duration) error {
	for end := time.Now().Add(patience); ; {
		_, err := c.client().Workers(ctx, false)
		if (err == nil) == want {
			return nil
		}
		if time.Now().After(end) {
			if err == nil {
				err = errors.New("the coordinator still runs")
			}
			return err
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// restart stops the service if it runs, and starts it.
func (c *command) restart(ctx context.Context, s service) error {
	if err := c.halt(ctx, s); err != nil {
		return err
	}
	var err error
	for range 20 { // just after it was stopped, launchd can refuse to start it
		if err = all(ctx, s.start); err == nil {
			if err = c.answers(ctx, true, 10*time.Second); err != nil {
				err = fmt.Errorf("%w; %s shows what it says", err, s.log)
			}
			return err
		}
		select {
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("the service does not start; without it, tugg coordinator runs the coordinator in a terminal: %w", err)
}

func (c *command) halt(ctx context.Context, s service) error {
	stopping := all(ctx, s.stop) // which fails when it does not run
	if err := c.answers(ctx, false, 30*time.Second); err != nil {
		return errors.Join(err, stopping)
	}
	return nil
}

// setup places the service. When it is there already, it starts it with this program, which can
// be a newer one.
func (c *command) setup(ctx context.Context, args []string) error {
	if os.Getenv("TUGG_DIR") != "" {
		return mistake("a service uses the usual directory; unset TUGG_DIR")
	}
	s, err := c.service()
	if err != nil {
		return err
	}
	again := exists(s.file)
	if !again {
		if _, err := c.client().Workers(ctx, false); err == nil {
			return errors.New("a coordinator runs in a terminal; stop it there first")
		}
		fmt.Fprintf(c.out, "tugg will place on this computer:\n  %s  (starts the coordinator when you log in)\n  %s  (settings, records, files)\ntugg uninstall removes both.\n", s.file, c.dir)
		if yes, err := c.agreed(args); err != nil || !yes {
			return err
		}
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.file), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(s.file, []byte(s.content), 0o644); err != nil {
		return err
	}
	if err := c.restart(ctx, s); err != nil {
		return err
	}
	if again {
		c.say("The coordinator runs again. What runs on workers has gone on.")
		return nil
	}
	c.say("The coordinator runs. Next: tugg worker add <address>, or tugg worker add local for this computer")
	return nil
}

// uninstall removes everything of tugg: from the workers first, because without the records here
// nobody would know what is there.
func (c *command) uninstall(ctx context.Context, args []string) error {
	s, err := c.service()
	if err != nil {
		return err
	}
	mine := []string{c.dir}
	served := false
	if os.Getenv("TUGG_DIR") == "" { // the service and the program belong to the usual one
		if served = exists(s.file); served {
			mine = append(mine, s.file)
		}
		if program := installed(); program != "" {
			mine = append(mine, program)
		}
	}
	if !slices.ContainsFunc(mine, exists) {
		c.say("There is nothing of tugg on this computer.")
		return nil
	}
	_, err = c.client().Workers(ctx, false)
	if err == nil && !served {
		return errors.New("a coordinator runs in a terminal; stop it there first")
	}
	stop := func() {}
	if err != nil && exists(filepath.Join(c.dir, "records.db")) {
		if stop, err = c.temporarily(ctx); err != nil {
			return fmt.Errorf("the coordinator does not start, so nobody knows whether workers still have things of tugg: %w", err)
		}
		defer stop()
	}
	if exists(filepath.Join(c.dir, "records.db")) {
		if left, err := c.leaveWorkers(ctx, args, mine); err != nil || !left {
			return err
		}
	} else if yes, err := c.delete(args, mine); err != nil || !yes {
		return err
	}
	stop()
	if served {
		if err := c.halt(ctx, s); err != nil {
			return err
		}
	}
	if name, err := os.ReadFile(filepath.Join(c.dir, "installation")); err == nil {
		mine = append(mine, links(strings.TrimSpace(string(name))))
	}
	for _, path := range mine {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	c.say("Everything of tugg is removed. A project's own tugg.toml stays.")
	return nil
}

func (c *command) delete(args []string, mine []string) (bool, error) {
	fmt.Fprintf(c.out, "tugg will delete on this computer:\n  %s\n", strings.Join(mine, "\n  "))
	return c.agreed(args)
}

// installed is the path of this program, if it is where the install script puts it.
func installed() string {
	program, err := os.Executable()
	if err != nil {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || program != filepath.Join(home, ".local", "bin", "tugg") {
		return ""
	}
	return program
}

// temporarily runs a coordinator inside this program.
func (c *command) temporarily(ctx context.Context) (stop func(), err error) {
	quiet := *c
	quiet.err = io.Discard
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- quiet.coordinator(ctx) }()
	stop = sync.OnceFunc(func() { cancel(); <-ended })
	if err := c.answers(ctx, true, 10*time.Second); err != nil {
		cancel()
		return nil, errors.Join(<-ended, err)
	}
	return stop, nil
}

// leaveWorkers ends the tasks and removes everything of tugg from the workers. It returns false
// if the user does not agree.
func (c *command) leaveWorkers(ctx context.Context, args []string, mine []string) (bool, error) {
	from := c.client()
	workers, err := from.Workers(ctx, false)
	if err != nil {
		return false, err
	}
	open, err := unended(ctx, from)
	if err != nil {
		return false, err
	}
	if len(open) > 0 {
		fmt.Fprintf(c.out, "tugg will cancel the tasks that have not ended: %d.\n", len(open))
	}
	if len(workers) > 0 {
		fmt.Fprintln(c.out, "tugg will remove everything it has placed on:")
		for _, w := range workers {
			fmt.Fprintf(c.out, "  %s\n", w.Name)
		}
	}
	if yes, err := c.delete(args, mine); err != nil || !yes {
		return false, err
	}
	for _, t := range open {
		if err := from.Cancel(ctx, t.ID); err != nil {
			return false, err
		}
	}
	for end := time.Now().Add(time.Minute); len(open) > 0; time.Sleep(100 * time.Millisecond) {
		if open, err = unended(ctx, from); err != nil {
			return false, err
		}
		if len(open) > 0 && time.Now().After(end) {
			return false, fmt.Errorf("task %d does not end", open[0].ID)
		}
	}
	problems := make([]error, len(workers))
	var removing sync.WaitGroup
	for i, w := range workers {
		removing.Go(func() {
			if problems[i] = from.RemoveWorker(ctx, w.Name, false); problems[i] == nil {
				c.say("Everything of tugg on %s is removed.", w.Name)
				c.stay(w)
			}
		})
	}
	removing.Wait()
	if err := errors.Join(problems...); err != nil {
		return false, fmt.Errorf("%w\nNothing was deleted on this computer, so that tugg still knows what is where. Give the command again when the worker answers", err)
	}
	return true, nil
}

func unended(ctx context.Context, from *client.Client) ([]api.Task, error) {
	tasks, err := from.Tasks(ctx)
	return slices.DeleteFunc(tasks, func(t api.Task) bool { return t.State.Ended() }), err
}
