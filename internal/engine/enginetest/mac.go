package enginetest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/runner"
)

// A Mac is what the tests of one need besides its engine.
type Mac struct {
	Outside   Outside
	Shell     func(ctx context.Context, script string) (string, error) // under the account
	Reconnect func(t *testing.T)                                       // after breaking the connection
	Other     engine.Engine                                            // of another installation under the same account
}

// TestMac checks what the kernel does in a container, and the engine itself on a Mac.
func TestMac(t *testing.T, e engine.Engine, m Mac) {
	b := newBench(t, e, m.Outside)
	other := newBench(t, m.Other, m.Outside)
	t.Cleanup(func() { b.clean(t); other.clean(t) })

	t.Run("nothing goes on after a step", func(t *testing.T) {
		if end, log := b.try(t, "orphan").run(); !end.Succeeded() {
			t.Fatalf("%+v\n%s", end, log)
		}
		if text, err := m.Shell(t.Context(), "pgrep -U $(id -u) -lf probe || true"); err != nil || strings.Contains(text, "sleep") {
			t.Errorf("these go on: %s %v", text, err)
		}
	})

	t.Run("read-only directories", func(t *testing.T) {
		// Go makes the directories of its modules like this.
		c := b.try(t)
		c.step.Command = []string{"sh", "-c", "mkdir -p $HOME/ro/deep ro/deep && touch $HOME/ro/deep/x ro/deep/x && chmod -R a-w $HOME/ro ro && chflags uchg ro/deep/x && mkdir kept && chmod +a 'everyone deny delete' kept"}
		if end, log := c.run(); !end.Succeeded() {
			t.Fatalf("%+v\n%s", end, log)
		}
		if err := b.engine.Keep(t.Context(), c.id, "read-only"); err != nil {
			t.Fatal(err)
		}
		c = b.try(t)
		c.from = engine.Source{Environment: "read-only"}
		c.step.Command = []string{"sh", "-c", "ls ro/deep/x $HOME/ro/deep/x && ! touch $HOME/ro/deep/y"}
		if end, log := c.run(); !end.Succeeded() {
			t.Errorf("%+v\n%s", end, log)
		}
		if end, log := b.try(t, "exit", "0").run(); !end.Succeeded() {
			t.Errorf("after them: %+v\n%s", end, log)
		}
	})

	// shell runs a script as a step, which has to succeed.
	shell := func(t *testing.T, caches []engine.Mount, script string) (*trial, string) {
		t.Helper()
		c := b.try(t)
		c.caches = caches
		c.step.Command = []string{"sh", "-ec", script}
		end, log := c.run()
		if !end.Succeeded() {
			t.Errorf("%s: %+v\n%s", script, end, log)
		}
		return c, log
	}
	cache := []engine.Mount{{Volume: "cache", Path: "~/Library/Caches/deep"}, {Volume: "outer", Path: "~/Library/Caches"}}

	t.Run("what a step protects", func(t *testing.T) {
		shell(t, cache, `mkdir ~/kept
			echo saved > ~/Library/Caches/deep/x
			chmod -R a-w ~/Library/Caches
			chmod +a 'everyone deny delete' ~/Library/Caches ~/kept
			chflags uchg ~/Library/Caches/deep/x ~/Library/Caches/deep
			! chmod 0 ~
			! chflags uchg ~`)
		if _, log := shell(t, cache, "cat ~/Library/Caches/deep/x; ls ~"); strings.Contains(log, "kept") || !strings.HasPrefix(log, "saved\n") {
			t.Errorf("the next one finds\n%s", log)
		}
	})

	t.Run("links to what is not the step's", func(t *testing.T) {
		shell(t, cache, "chflags -R nouchg ~/Library/Caches; chmod -R u+w ~/Library/Caches; rm -rf ~/Library/Caches; ln -s ~/.tugg ~/Library/Caches")
		if _, log := shell(t, cache, "ls ~/Library/Caches/deep"); log != "" {
			t.Errorf("a cache behind a link was kept: %s", log)
		}
		// An environment can have such a link too.
		if text, err := m.Shell(t.Context(), "mkdir -p ~/.tugg/deep; touch ~/.tugg/deep/x"); err != nil {
			t.Fatal(text, err)
		}
		c, _ := shell(t, nil, "mkdir -p ~/Library; ln -s ~/.tugg ~/Library/Caches")
		if err := b.engine.Keep(t.Context(), c.id, "linked"); err != nil {
			t.Fatal(err)
		}
		c = b.try(t, "exit", "0")
		c.from, c.caches = engine.Source{Environment: "linked"}, cache[:1]
		c.begin()
		if log := c.log(); !strings.Contains(log, "not a directory") {
			t.Errorf("a cache was placed behind a link:\n%s", log)
		}
		if text, err := m.Shell(t.Context(), "rm ~/.tugg/deep/x && rmdir ~/.tugg/deep"); err != nil {
			t.Error("what was behind the link is gone: ", text, err)
		}
		c = b.try(t)
		c.step.Command = []string{"sh", "-c", "ln -s ~ out"}
		c.step.Outputs = []string{"out/.ssh/**"}
		if end, log := c.run(); !strings.Contains(end.Problem, "not the step's") || len(end.Outputs) > 0 {
			t.Errorf("the account's keys are an output: %+v\n%s", end, log)
		}
	})

	t.Run("what macOS keeps for a step", func(t *testing.T) {
		shell(t, nil, `perl -e 'defined shmget(0x74756767, 4096, 01600) && defined semget(0x74756767, 1, 01600) or die $!'
			defaults write com.example.tugg-probe word left
			defaults read com.example.tugg-probe word
			! launchctl submit -l com.example.tugg-probe -- /bin/sleep 1000`)
		if text, err := m.Shell(t.Context(), `ipcs | grep "$(id -un)"; launchctl list | grep com.example; true`); err != nil || text != "" {
			t.Errorf("after the step there is still: %s %v", text, err)
		}
		shell(t, nil, "! defaults read com.example.tugg-probe")
	})

	t.Run("what the owner has installed", func(t *testing.T) {
		c := b.try(t)
		c.step.Command = []string{"sh", "-c", "! ls /usr/local && ! ls /opt/homebrew"}
		if end, log := c.run(); !end.Succeeded() {
			t.Errorf("a step sees it: %+v\n%s", end, log)
		}
	})

	t.Run("programs outside the sandbox", func(t *testing.T) {
		c := b.try(t)
		c.offline = true
		c.step.Command = []string{"/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", "/usr/bin/true"}
		if end, log := c.run(); end.Succeeded() || end.Network.Used() {
			t.Errorf("a sandbox opened inside another: %+v\n%s", end, log)
		}
		c = b.try(t)
		c.offline = true
		c.step.Command = []string{"/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", "/usr/bin/true"}
		c.step.Outside = []string{"/usr/bin/sandbox-exec"}
		if end, log := c.run(); !end.Succeeded() || !strings.Contains(end.Network.Unwatched, "/usr/bin/sandbox-exec") {
			t.Errorf("a program outside: %+v\n%s", end, log)
		}
	})

	t.Run("the connection breaks", func(t *testing.T) {
		c := b.try(t, "count", "60", "1") // for three seconds
		c.begin()
		m.Reconnect(t)
		log := c.log()
		if end, _, _ := c.ending(); end == nil || !end.Succeeded() || strings.Count(log, "line ") != 60 {
			t.Errorf("without a connection it did not go on: %+v\n%s", end, log)
		}
	})

	t.Run("two installations", func(t *testing.T) {
		first, second, never := b.try(t, "count", "40", "1"), other.try(t, "exit", "0"), other.try(t, "exit", "0")
		first.begin()
		second.begin()
		never.begin()
		ctx, cancel := first.context()
		defer cancel()
		if err := m.Other.End(ctx, never.id); err != nil {
			t.Error(err)
		}
		if end, network, _ := never.ending(); end != nil || network != nil {
			t.Errorf("one that was ended while it waited has the record %+v, %+v", end, network)
		}
		if use, err := m.Other.Measure(ctx, second.id); err != nil || use != (engine.Use{}) {
			t.Errorf("one that waits uses %+v, %v", use, err)
		}
		if end, _, _ := second.ending(); end != nil {
			t.Errorf("the second did not wait: %+v", end)
		}
		if log := first.log(); strings.Count(log, "line ") != 40 {
			t.Errorf("the first was disturbed:\n%s", log)
		}
		for _, c := range []*trial{first, second} {
			c.log()
			if end, _, _ := c.ending(); end == nil || !end.Succeeded() {
				t.Errorf("%s ended with %+v", c.id, end)
			}
		}
	})

	t.Run("a cache after its attempt was killed", func(t *testing.T) {
		c := b.try(t)
		c.caches = cache
		c.step.Command = []string{"sh", "-c", "echo saved > ~/Library/Caches/deep/x && ./probe sleep"}
		c.begin()
		c.ready()
		if text, err := m.Shell(t.Context(), `pkill -KILL -U $(id -u) -f "supervise$"; sleep 1; pgrep -U $(id -u) -lf "/runner-[0-9a-f]* run"`); err == nil {
			t.Errorf("the runner goes on: %s", text)
		}
		c.log()
		if _, log := shell(t, cache, "cat ~/Library/Caches/deep/x"); log != "saved\n" {
			t.Errorf("the cache is gone: %s", log)
		}
		if end, _, _ := c.ending(); end != nil {
			t.Errorf("it has the record %+v", end)
		}
	})
}

// TestSystems looks at each system that a Mac offers for machines, and removes everything.
func TestSystems(t *testing.T, e engine.Engine, outside Outside) {
	b := newBench(t, e, outside)
	t.Cleanup(func() { b.clean(t) })
	for _, image := range b.machine.Images {
		c := b.try(t)
		c.from, c.memory = engine.Source{Image: image}, engine.Memory{Limit: 2 << 30}
		c.step.Command = []string{"sh", "-ec", `sw_vers -productVersion; csrutil status; ps ax | wc -l; date +%Z; ifconfig en0 | grep "inet "
			sudo launchctl print system > /dev/null
			curl -sS -m 20 -o /dev/null -w 'answer %{http_code}\n' https://www.apple.com
			xcrun --find clang
			echo 'int main(void) { return 0; }' > a.c && clang a.c -o a && ./a
			echo 'import Foundation; print("Swift", ProcessInfo.processInfo.processorCount)' > b.swift && swiftc b.swift -o b && ./b`}
		end, log := c.run()
		on, wants := strings.Contains(log, "status: enabled"), strings.HasSuffix(image, ","+engine.Protected)
		if !end.Succeeded() || on != wants || !strings.Contains(log, "UTC") {
			t.Errorf("%s: %+v", image, end)
		}
		t.Logf("%s\n%s", image, log)
	}
}

// TestAlone checks steps that have a machine with macOS for themselves.
func TestAlone(t *testing.T, e engine.Engine, m Mac) {
	b := newBench(t, e, m.Outside)
	t.Cleanup(func() { b.clean(t) })
	shell := func(t *testing.T, from engine.Source, caches []engine.Mount, script string) (*trial, string) {
		t.Helper()
		c := b.try(t)
		c.from, c.caches = from, caches
		c.step.Command = []string{"sh", "-ec", script}
		end, log := c.run()
		if !end.Succeeded() {
			t.Errorf("%s: %+v\n%s", script, end, log)
		}
		return c, log
	}

	t.Run("what a step finds", func(t *testing.T) {
		_, log := shell(t, b.empty(), nil, `test "$(id -un) $HOME $PWD" = "tugg /Users/tugg /Users/tugg/work"
			test "$(sudo id -u)" = 0
			test "$(ulimit -n)" -gt 10000
			test -z "$SSH_CONNECTION$SUDO_USER"
			touch "$TMPDIR/x"
			echo 'int main() { return 7; }' > a.c
			cc -o a a.c
			./a || test $? = 7
			git --version >&2
			! ls /opt/homebrew
			echo "now $(date +%s)"`)
		_, now, _ := strings.Cut(log, "now ")
		if at, err := strconv.ParseInt(strings.TrimSpace(now), 10, 64); err != nil || time.Since(time.Unix(at, 0)).Abs() > time.Minute {
			t.Errorf("the clock says %q, %v", now, err)
		}
	})

	t.Run("what an environment installs with all rights", func(t *testing.T) {
		c, _ := shell(t, b.empty(), nil, `sudo mkdir -p /usr/local/bin /Library/Example
			printf '#!/bin/sh\necho installed\n' | sudo tee /usr/local/bin/example > /dev/null
			sudo chmod 755 /usr/local/bin/example
			sudo touch /Library/Example/x`)
		if err := b.engine.Keep(t.Context(), c.id, "installed"); err != nil {
			t.Fatal(err)
		}
		if _, log := shell(t, engine.Source{Environment: "installed"}, nil, "example; ls /Library/Example"); log != "installed\nx\n" {
			t.Errorf("the next one finds %q", log)
		}
	})

	t.Run("caches in the home directory", func(t *testing.T) {
		cache := []engine.Mount{{Volume: "deep", Path: "~/Library/Caches/tool/deep"}, {Volume: "outer", Path: "~/Library/Caches/tool"}}
		shell(t, b.empty(), cache, `echo saved > ~/Library/Caches/tool/deep/x
			echo saved > ~/Library/Caches/tool/y
			chmod -R a-w ~/Library/Caches/tool
			sudo chflags schg ~/Library/Caches/tool/y`)
		if _, log := shell(t, b.empty(), cache, "cat ~/Library/Caches/tool/deep/x ~/Library/Caches/tool/y"); log != "saved\nsaved\n" {
			t.Errorf("the next one finds %q", log)
		}
	})

	t.Run("the connection breaks", func(t *testing.T) {
		c := b.try(t, "count", "240", "1") // for twelve seconds, of which the machine needs half to start
		c.begin()
		m.Reconnect(t)
		log := c.log()
		if end, _, _ := c.ending(); end == nil || !end.Succeeded() || strings.Count(log, "line ") != 240 {
			t.Errorf("without a connection it did not go on: %+v\n%s", end, log)
		}
	})

	t.Run("more machines than macOS allows", func(t *testing.T) {
		first, second, third := b.try(t, "sleep"), b.try(t, "sleep"), b.try(t, "exit", "0")
		first.begin()
		second.begin()
		ctx, cancel := third.context()
		defer cancel()
		conn, err := b.engine.Talk(ctx, engine.Talk{Environment: runnerEnvironment, Command: []string{runner.InImage, "receive"}, Mounts: third.mounts(false)})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		got, err := runner.Deliver(conn, third.step, nil, func(f runner.File) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(third.files[f.Sum])), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.engine.Begin(ctx, third.attempt(got.Program)); !errors.Is(err, engine.ErrFull) {
			t.Errorf("a third machine: %v", err)
		}
		if err := b.engine.End(ctx, first.id); err != nil {
			t.Error(err)
		}
		third.start(got.Program)
		log := third.log()
		if end, _, _ := third.ending(); end == nil || !end.Succeeded() {
			t.Errorf("when there was room again: %+v\n%s", end, log)
		}
		if err := b.engine.End(ctx, second.id); err != nil {
			t.Error(err)
		}
	})
}
