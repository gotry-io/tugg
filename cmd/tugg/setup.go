package main

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/client"
)

// A service has the coordinator started when its user logs in.
type service struct {
	file    string
	content string
	start   [][]string
	stop    [][]string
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
	fmt.Fprint(c.out, "Go on? [y/N] ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false, nil // nobody is there to agree
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func all(ctx context.Context, commands [][]string) error {
	for _, one := range commands {
		if text, err := exec.CommandContext(ctx, one[0], one[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", strings.Join(one, " "), err, strings.TrimSpace(string(text)))
		}
	}
	return nil
}

func (c *command) setup(ctx context.Context, args []string) error {
	if os.Getenv("TUGG_DIR") != "" {
		return mistake("a service uses the usual directory; unset TUGG_DIR")
	}
	s, err := c.service()
	if err != nil {
		return err
	}
	if _, err := c.client().Workers(ctx); err == nil {
		return errors.New("a coordinator runs already")
	}
	fmt.Fprintf(c.out, "tugg will place on this computer:\n  %s  (starts the coordinator when you log in)\n  %s  (settings, records, files)\ntugg uninstall removes both.\n", s.file, c.dir)
	if yes, err := c.agreed(args); err != nil || !yes {
		return err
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
	if err := all(ctx, s.start); err != nil {
		return err
	}
	for range 50 {
		if _, err = c.client().Workers(ctx); err == nil {
			c.say("The coordinator runs. Next: tugg worker add <machine>")
			return nil
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("the coordinator was started and does not answer: %w", err)
}

func (c *command) uninstall(ctx context.Context, args []string) error {
	s, err := c.service()
	if err != nil {
		return err
	}
	workers, err := c.client().Workers(ctx)
	if err == nil && len(workers) > 0 {
		return fmt.Errorf("%s still has things of tugg; remove them first with: tugg worker remove %s", workers[0].Name, workers[0].Name)
	}
	if err != nil && !errors.Is(err, client.ErrAway) {
		return err
	}
	if _, there := os.Stat(filepath.Join(c.dir, "records.db")); err != nil && there == nil {
		return errors.New("the coordinator does not run, so nobody knows whether workers still have things of tugg; start it first with: tugg coordinator")
	}
	fmt.Fprintf(c.out, "tugg will stop the coordinator and delete:\n  %s\n  %s\n", s.file, c.dir)
	if yes, err := c.agreed(args); err != nil || !yes {
		return err
	}
	if _, err := os.Stat(s.file); err == nil {
		if err := all(ctx, s.stop); err != nil {
			return err
		}
		if err := os.Remove(s.file); err != nil {
			return err
		}
	}
	if _, err := c.client().Workers(ctx); err == nil {
		return errors.New("a coordinator still runs in a terminal; stop it there first")
	}
	return os.RemoveAll(c.dir)
}
