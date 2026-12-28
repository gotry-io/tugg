package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// website has the install script of the latest version. Nothing but tugg upgrade asks it.
var website = "https://tugg.gotry.io"

var scriptVersion = regexp.MustCompile(`(?m)^VERSION="([0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.-]*)"$`)

// upgrade runs the install script of the latest version, which checks what it downloads, and then
// has the coordinator started with the new program.
func (c *command) upgrade(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return mistake("tugg upgrade takes nothing after it; for a command of the project with this name: tugg run -- upgrade")
	}
	program := installed()
	if program == "" {
		return errors.New("this tugg was not placed by the install script; bring it up to date in the way it came here")
	}
	script, version, err := latest(ctx, website+"/install.sh")
	if err != nil {
		return fmt.Errorf("looking for the latest version: %w", err)
	}
	if version == versionText() {
		c.say("tugg %s is the latest version.", version)
		return nil
	}
	c.say("tugg %s is here, and the latest version is %s.", versionText(), version)
	// The service belongs to the usual directory.
	env := slices.DeleteFunc(os.Environ(), func(one string) bool { return strings.HasPrefix(one, "TUGG_DIR=") })
	if err := c.runs(ctx, append(env, "TUGG_NO_SETUP=1"), "sh", "-c", script); err != nil {
		return fmt.Errorf("the install script failed: %w", err)
	}
	s, err := c.service()
	if err != nil {
		return err
	}
	if exists(s.file) {
		if err := c.runs(ctx, env, program, "setup"); err != nil {
			return fmt.Errorf("tugg %s is installed, and the coordinator was not started with it: %w", version, err)
		}
		return nil
	}
	if _, err := c.client().Workers(ctx, false); err == nil {
		c.say("The coordinator that runs in a terminal is still the old one. Stop it and start it again.")
	}
	return nil
}

func (c *command) runs(ctx context.Context, env []string, name string, args ...string) error {
	one := exec.CommandContext(ctx, name, args...)
	one.Env, one.Stdout, one.Stderr = env, c.out, c.err
	return one.Run()
}

// latest fetches an install script, and says which version it installs.
func latest(ctx context.Context, from string) (script, version string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return "", "", err
	}
	safe := http.Client{CheckRedirect: func(next *http.Request, before []*http.Request) error {
		if len(before) >= 10 || next.URL.Scheme != request.URL.Scheme { // it is going to be run
			return fmt.Errorf("it leads to %s", next.URL)
		}
		return nil
	}}
	answer, err := safe.Do(request)
	if err != nil {
		return "", "", err
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("%s answers %s", from, answer.Status)
	}
	const most = 1 << 20
	text, err := io.ReadAll(io.LimitReader(answer.Body, most+1))
	if err != nil {
		return "", "", err
	}
	found := scriptVersion.FindSubmatch(text)
	if len(text) > most || found == nil {
		return "", "", fmt.Errorf("%s is not an install script of tugg", from)
	}
	return string(text), string(found[1]), nil
}
