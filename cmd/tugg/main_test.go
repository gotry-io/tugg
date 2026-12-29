package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/config"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/ssh"
)

var program = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "tugg")
	if err != nil {
		return "", err
	}
	make := exec.Command("make", "-s", "-C", "../..", "runners")
	if text, err := make.CombinedOutput(); err != nil {
		return "", errors.Join(err, errors.New(string(text)))
	}
	to := filepath.Join(dir, "tugg")
	text, err := exec.Command("go", "build", "-o", to, ".").CombinedOutput()
	return to, errors.Join(err, errors.New(string(text)))
})

func TestMain(m *testing.M) {
	code := m.Run()
	if to, _ := program(); to != "" {
		os.RemoveAll(filepath.Dir(to))
	}
	os.Exit(code)
}

// testImage is one with a shell. It can be named elsewhere, where the usual registry cannot be reached.
var testImage = cmp.Or(os.Getenv("TUGG_TEST_IMAGE"), "alpine:3.22")

// A place is a coordinator of its own and a project, on this machine as the worker.
type place struct {
	t           *testing.T
	program     string
	dir         string // of the coordinator
	project     string
	env         []string
	coordinator *exec.Cmd
}

func newPlace(t *testing.T, commands string) *place {
	t.Helper()
	return newPlaceOn(t, "local", commands)
}

func newPlaceOn(t *testing.T, address, commands string, env ...string) *place {
	t.Helper()
	worker := ssh.Host(address)
	if _, err := os.Stat("/var/run/docker.sock"); err != nil {
		t.Skipf("Docker does not run here: %v", err)
	}
	to, err := program()
	if to == "" || err != nil && strings.TrimSpace(err.Error()) != "" {
		t.Fatalf("building tugg: %v", err)
	}
	dir, err := os.MkdirTemp("", "tugg") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	p := &place{t: t, program: to, dir: dir, project: t.TempDir(), env: append(append(os.Environ(), "TUGG_DIR="+dir), env...)}
	p.idle()
	t.Cleanup(func() { os.RemoveAll(dir) })
	p.write("tugg.toml", `
[environment]
image = "`+testImage+`"
caches = ["/cache", "own"]
shared-caches = ["/shared"]
[[environment.install]]
run = "echo a tool > /usr/local/bin/tool; cat lock >> /usr/local/bin/tool"
files = ["lock"]
`+commands)
	p.write("lock", "version 1\n")
	if text, err := exec.Command("git", "-C", p.project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	p.start()
	p.say(worker, `memory = "1GB"`, "cpus = 2")
	t.Cleanup(func() {
		p.t = t
		if _, err := os.Stat(p.dir); err != nil {
			return // the test has uninstalled it
		}
		if p.coordinator == nil {
			p.start()
		}
		if out, code := p.tugg("worker", "remove", worker); code != 0 {
			t.Errorf("removing the worker: %s", out)
		}
		label := "label=tugg=" + p.installation()
		p.stop(os.Interrupt)
		for _, list := range [][]string{{"ps", "--all"}, {"volume", "ls"}, {"images", "--all"}} {
			left, err := exec.Command("docker", append(list, "--quiet", "--filter", label)...).Output()
			if err != nil || len(left) > 0 {
				t.Errorf("docker %v still has %s, %v", list, left, err)
			}
		}
	})
	if out, code := p.tugg("worker", "add", address); code != 0 {
		t.Fatalf("adding a worker: %s", out)
	}
	return p
}

// idle makes the machine look idle to the coordinator, because a step would wait while these
// tests, which run side by side, keep it busy. It replaces what tells the load: top on macOS, and
// on Linux head, which reads /proc/stat.
func (p *place) idle() {
	p.t.Helper()
	bin := p.t.TempDir()
	for name, script := range map[string]string{
		"top":  "echo 'CPU usage: 0.0% user, 0.0% sys, 100.0% idle'",
		"head": "echo cpu 0 0 0 $(date +%s%N) 0 0 0 0 0 0",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			p.t.Fatal(err)
		}
	}
	path := ""
	for _, one := range p.env {
		if value, ok := strings.CutPrefix(one, "PATH="); ok {
			path = value
		}
	}
	p.env = append(p.env, "PATH="+bin+":"+path)
}

func (p *place) installation() string {
	p.t.Helper()
	b, err := os.ReadFile(filepath.Join(p.dir, "installation"))
	if err != nil {
		p.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func (p *place) write(name, text string) {
	p.t.Helper()
	full := filepath.Join(p.project, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o755), os.WriteFile(full, []byte(text), 0o644)); err != nil {
		p.t.Fatal(err)
	}
}

// say writes what the owner says about a worker.
func (p *place) say(worker string, lines ...string) {
	p.t.Helper()
	text := "[worker.\"" + worker + "\"]\n" + strings.Join(lines, "\n")
	if err := os.WriteFile(filepath.Join(p.dir, config.FileName), []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *place) command(args ...string) *exec.Cmd {
	c := exec.CommandContext(p.t.Context(), p.program, args...)
	c.Dir, c.Env = p.project, p.env
	return c
}

func (p *place) start() {
	p.t.Helper()
	c := p.command("coordinator")
	c = exec.Command(c.Path, c.Args[1:]...) // it has to outlive the context, for the cleaning
	c.Env = p.env
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.coordinator = c
	for range 200 {
		if _, code := p.tugg("worker", "list"); code == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.t.Fatal("the coordinator does not answer")
}

func (p *place) stop(by os.Signal) {
	p.t.Helper()
	if err := p.coordinator.Process.Signal(by); err != nil {
		p.t.Error(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- p.coordinator.Wait() }()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		p.t.Error("the coordinator does not stop")
		p.coordinator.Process.Kill()
	}
	p.coordinator = nil
}

// tugg runs it to its end, and returns everything it wrote.
func (p *place) tugg(args ...string) (string, int) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := p.command(args...)
	c = exec.CommandContext(ctx, c.Path, c.Args[1:]...)
	c.Dir, c.Env = p.project, p.env
	out, err := c.CombinedOutput()
	var end *exec.ExitError
	if err != nil && !errors.As(err, &end) {
		p.t.Fatal(err)
	}
	return string(out), c.ProcessState.ExitCode()
}

func (p *place) expect(code int, says []string, args ...string) string {
	p.t.Helper()
	out, got := p.tugg(args...)
	if got != code {
		p.t.Errorf("%v ended with %d, want %d:\n%s", args, got, code, out)
	}
	for _, text := range says {
		if !strings.Contains(out, text) {
			p.t.Errorf("%v did not say %q:\n%s", args, text, out)
		}
	}
	return out
}

func TestTasks(t *testing.T) {
	t.Parallel()
	p := newPlace(t, `
[command."sh build"]
outputs = ["dist/**"]
[command."sh both"]
memory = "64MB"
cpus = 1
[command.short]
run = "echo began; sleep 60"
timeout = "1s"
[command.greedy] # what takes too much says that it goes first, so the shell goes on
run = "(echo 1000 > /proc/self/oom_score_adj; head -c 300000000 /dev/zero | tail | wc -c); echo went on"
memory = "64MB"
[command.forgot]
run = "true"
outputs = ["nowhere/*"]
[environments.other]
image = "`+testImage+`"
caches = ["/cache", "own"]
shared-caches = ["/shared"]
[command."sh -c echo always there"]
in = "other"
`)
	p.write("build", "mkdir -p dist/x && cat /usr/local/bin/tool > dist/x/tool && ln -s x/tool dist/link && chmod +x dist/x/tool && echo built && git --version 2>&1 | head -1")
	p.expect(0, []string{"Making the environment, 1 of 1", "built\n", "Files brought back: 2.", "sh build succeeded on local"}, "sh", "build")
	if b, err := os.ReadFile(filepath.Join(p.project, "dist", "link")); err != nil || string(b) != "a tool\nversion 1\n" {
		t.Errorf("the output contains %q, %v", b, err)
	}

	// The environment is there now, until the file it was made from changes.
	if out := p.expect(0, []string{"version 1"}, "cat", "/usr/local/bin/tool"); strings.Contains(out, "Making") {
		t.Errorf("the environment was made again:\n%s", out)
	}
	p.write("lock", "version 2\n")
	p.expect(0, []string{"Making", "version 2"}, "cat", "/usr/local/bin/tool")

	// A changed file of the project is seen, and a cache is kept.
	p.write("data", "one")
	p.expect(0, []string{"one"}, "sh", "-c", "cat data; cp data /cache/")
	p.write("data", "two")
	p.expect(0, []string{"onetwo"}, "sh", "-c", "cat /cache/data data")

	// One in the project belongs to one step at a time, and the next one finds what it has left.
	// One that is shared is there for another project too, and the others are not.
	p.write("own/seen", "not a part of the project's files\n")
	p.write(".gitignore", "own\n")
	p.expect(0, nil, "sh", "-c", "[ ! -e own/seen ] && echo first > own/mine && echo first > /shared/file")
	p.write("both", "exec 9>>own/lock; flock -n 9 && sleep 2")
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() {
			p.expect(0, nil, "sh", "both")
		})
	}
	both.Wait()
	p.expect(0, []string{"first"}, "sh", "-c", "[ ! -e own/lock ] || cat own/mine")
	other := *p
	other.project = t.TempDir()
	if text, err := exec.Command("sh", "-c", `cp "$1/tugg.toml" "$1/lock" "$2" && git -C "$2" init --quiet`, "sh", p.project, other.project).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	other.expect(0, []string{"first"}, "sh", "-c", "[ ! -e own/mine ] && [ ! -e /cache/data ] && cat /shared/file")

	// Another environment of the project has other tools and caches, and the same files.
	p.expect(0, []string{"first", "(other)"}, "--in", "other", "sh", "-c", "[ ! -e /usr/local/bin/tool ] && [ ! -e own/mine ] && [ ! -e /cache/data ] && cat data /shared/file && echo second > own/mine")
	p.expect(0, []string{"second"}, "--in", "other", "cat", "own/mine")
	p.expect(0, []string{"first"}, "cat", "own/mine")
	p.expect(0, []string{"always there (other) succeeded"}, "sh", "-c", "echo always there")
	p.expect(0, []string{"cat own/mine (other)"}, "status")
	p.expect(unfinished, []string{"it has: other"}, "--in", "othr", "true")

	p.expect(7, []string{"to the error output", "exit code 7"}, "sh", "-c", "echo to the error output >&2; exit 7")
	p.expect(127, []string{"nonsense"}, "nonsense")
	p.expect(137, []string{"began", "time limit of 1s"}, "short")
	p.expect(1, []string{"went on", "ran out of memory"}, "greedy")
	p.expect(1, []string{"nowhere/*"}, "forgot")
	p.expect(0, []string{"/work/sub"}, "sh", "-c", "mkdir -p sub; cd sub; pwd")
	p.expect(0, []string{"local", "succeeded", "failed"}, "status")
	p.expect(0, []string{"built\n"}, "log", "1")
	p.expect(unfinished, []string{"no record"}, "log", "99")
}

// Outputs come back into a project in which people go on working.
func TestOutputsAndWorkThatGoesOn(t *testing.T) {
	t.Parallel()
	p := newPlace(t, `
[command."sh make 3"]
outputs = ["out/*"]
memory = "64MB"
cpus = 1
[command."sh make 0"]
outputs = ["out/*"]
memory = "64MB"
cpus = 1
`)
	p.write("make", "sleep $1; mkdir out; echo \"made in $1\" | tee out/a > out/b; echo same > out/c")
	is := func(want map[string]string) {
		t.Helper()
		for name, text := range want {
			if b, err := os.ReadFile(filepath.Join(p.project, name)); err != nil || string(b) != text {
				t.Errorf("%s is %q, want %q, %v", name, b, text, err)
			}
		}
	}
	p.write("out/a", "old\n")
	p.expect(0, []string{"Files brought back: 3."}, "sh", "make", "0")
	is(map[string]string{"out/a": "made in 0\n", "out/b": "made in 0\n"})

	// A person writes one of them while the command runs, and another happens to be the same.
	c := p.command("sh", "make", "3")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	p.write("out/a", "by hand\n")
	p.write("out/c", "same\n")
	_ = c.Wait()
	is(map[string]string{"out/a": "by hand\n", "out/b": "made in 3\n"})
	if text := out.String(); c.ProcessState.ExitCode() != unfinished || !strings.Contains(text, "out/a") || strings.Contains(text, "out/c") || !strings.Contains(text, "tugg fetch 2") {
		t.Errorf("it ended with %d and said:\n%s", c.ProcessState.ExitCode(), text)
	}
	p.expect(0, []string{"Files brought back: 3."}, "fetch", "2", "there")
	is(map[string]string{"there/out/a": "made in 3\n", "there/out/c": "same\n", "out/a": "by hand\n"})
	p.expect(unfinished, []string{"there"}, "fetch", "2", "there")
	p.expect(unfinished, []string{"no record"}, "fetch", "99", "elsewhere")

	// The one that was given first ends last. Its outputs are the older ones.
	first := p.command("sh", "make", "3")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	p.expect(0, nil, "sh", "make", "0")
	_ = first.Wait()
	is(map[string]string{"out/a": "made in 0\n", "out/b": "made in 0\n"})

	// The one that was given last ends last, after another has brought its outputs back meanwhile.
	first = p.command("sh", "make", "0")
	last := p.command("sh", "make", "3")
	if err := errors.Join(first.Start(), last.Start()); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	if err := last.Wait(); err != nil && !strings.Contains(err.Error(), "125") {
		t.Error(err)
	}
}

func TestWhatCannotRun(t *testing.T) {
	t.Parallel()
	p := newPlace(t, "[command.big]\nmemory = \"900GB\"\n")
	p.expect(unfinished, []string{"900 GB", "could not be run"}, "big")
	p.write("lock", "x")
	if err := os.Remove(filepath.Join(p.project, "lock")); err != nil {
		t.Fatal(err)
	}
	p.expect(unfinished, []string{`no file of the project fits "lock"`}, "true")
	p.write("tugg.toml", "[environment]\nimage = \"alpine:3.22\"\nimagee = 1\n")
	p.expect(unfinished, []string{"imagee"}, "true")
	p.write("tugg.toml", "[environment]\nimage = \"not a name\"\n")
	p.expect(unfinished, []string{"not a name", "could not be run"}, "true")
	p.write("tugg.toml", "[environment]\nimage = \""+testImage+"\"\n[[environment.install]]\nrun = \"echo first\"\n[[environment.install]]\nrun = \"echo no; exit 4\"\n")
	p.expect(unfinished, []string{"no\n", "the environment cannot be made", "exit code 4"}, "true")
	p.kept(1)
}

// kept checks that the coordinator knows every environment that is on the worker, because it
// removes only those. The one that holds the runner is not made for a project.
func (p *place) kept(want int) {
	p.t.Helper()
	out, err := exec.Command("docker", "images", "--filter", "label=tugg="+p.installation(), "--format", "{{.Tag}}").Output()
	if err != nil {
		p.t.Fatal(err)
	}
	there := slices.DeleteFunc(strings.Fields(string(out)), func(id string) bool { return strings.HasPrefix(id, "runner-") })
	records, err := ledger.Open(filepath.Join(p.dir, "records.db"))
	if err != nil {
		p.t.Fatal(err)
	}
	defer records.Close()
	kept, err := records.Kept("local")
	if err != nil {
		p.t.Fatal(err)
	}
	if len(there) != want {
		p.t.Errorf("%d environments are there, want %d", len(there), want)
	}
	for _, id := range there {
		if !slices.ContainsFunc(kept, func(k ledger.Kept) bool { return k.Kind == engine.KindEnvironment && k.ID == id }) {
			p.t.Errorf("the environment %s is on the worker, and the coordinator does not know it", id)
		}
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	p := newPlace(t, "")
	c := p.command("sh", "-c", "echo began; sleep 100")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("1", "began")
	p.expect(0, nil, "cancel", "1")
	_ = c.Wait()
	if c.ProcessState.ExitCode() != unfinished || !strings.Contains(out.String(), "it was canceled") {
		t.Errorf("a canceled task ended with %d:\n%s", c.ProcessState.ExitCode(), out.String())
	}
	// Ctrl-C ends the watching, not the task.
	c = p.command("sh", "-c", "echo began; sleep 3; echo finished")
	out.Reset()
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("2", "began")
	if err := c.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	if c.ProcessState.ExitCode() != 130 || !strings.Contains(out.String(), "tugg log 2") {
		t.Errorf("after Ctrl-C it ended with %d:\n%s", c.ProcessState.ExitCode(), out.String())
	}
	p.expect(0, []string{"began\nfinished\n", "succeeded"}, "log", "2")
}

// waitFor waits until the log of a task has a text.
func (p *place) waitFor(task, text string) {
	p.t.Helper()
	path := filepath.Join(p.dir, "tasks", task)
	var said []byte
	for range 600 {
		var err error
		if said, err = os.ReadFile(path); err == nil && bytes.Contains(said, []byte(text+"\n")) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.t.Fatalf("task %s did not write %q, but %q", task, text, said)
}

// The coordinator is killed while a task runs. The next one goes on with the same attempt.
func TestTheCoordinatorIsKilled(t *testing.T) {
	t.Parallel()
	p := newPlace(t, "")
	c := p.command("sh", "-c", "for i in 1 2 3 4 5 6; do echo line $i; sleep 1; done; exit 5")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("1", "line 2")
	p.stop(os.Kill)
	time.Sleep(2 * time.Second)
	p.start()
	_ = c.Wait()
	const lines = "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\n"
	watched := ""
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "line") {
			watched += line
		}
	}
	if c.ProcessState.ExitCode() != 5 || watched != lines {
		t.Errorf("who watched saw this, and exit code %d:\n%s", c.ProcessState.ExitCode(), out.String())
	}
	p.expect(5, []string{lines, "exit code 5"}, "log", "1")
}

// A command can use the memory that no other one needs, and only as long as that is so. It sees a limit
// only if that is one of the project's.
func TestMemoryIsLent(t *testing.T) {
	t.Parallel()
	commands := ""
	for _, one := range []string{"sh sees", "touch /cache/first", "touch /cache/second"} {
		commands += "[command.\"" + one + "\"]\nmemory = \"64MB\"\n"
	}
	p := newPlace(t, commands)
	p.say("local", `memory = "1GB"`, "cpus = 3")
	p.write("sees", "cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory/memory.limit_in_bytes 2>/dev/null; true")
	p.expect(0, []string{"67108864\n"}, "sh", "sees")
	if out := p.expect(0, nil, "sh", "./sees"); regexp.MustCompile(`(?m)^\d+$`).MatchString(out) {
		t.Errorf("a command that has not declared its memory sees a limit:\n%s", out)
	}

	p.write("wait", "echo began; until [ -e /cache/$1 ]; do sleep 0.1; done")
	p.expect(0, nil, "sh", "-c", "touch /cache/first /cache/second")
	for _, name := range []string{"first", "second"} { // so that it is known how little they need
		p.expect(0, nil, "sh", "wait", name)
	}
	p.expect(0, nil, "sh", "-c", "rm /cache/first /cache/second")
	// have waits until so many commands run, and each has a limit that is right, as Docker says.
	have := func(commands int, right func(mb int) bool) {
		t.Helper()
		var said string
		for range 300 {
			out, err := exec.Command("sh", "-c", `docker ps --quiet --filter label=tugg=$1 --filter label=tugg.kind=attempt |
				xargs docker inspect --format '{{.HostConfig.Memory}}'`, "sh", p.installation()).CombinedOutput()
			said = string(out)
			limits := strings.Fields(said)
			if err == nil && len(limits) == commands && !slices.ContainsFunc(limits, func(limit string) bool {
				bytes, err := strconv.Atoi(limit)
				return err != nil || !right(bytes>>20)
			}) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("not %d commands, or not with the memory that they should have. Docker says:\n%s", commands, said)
	}
	all, part := func(mb int) bool { return mb > 900 }, func(mb int) bool { return mb < 600 }
	first, second := p.command("sh", "wait", "first"), p.command("sh", "wait", "second")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	have(1, all)
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	have(2, part)
	p.expect(0, nil, "touch", "/cache/second")
	if err := second.Wait(); err != nil {
		t.Error(err)
	}
	have(1, all)
	p.expect(0, nil, "touch", "/cache/first")
	if err := first.Wait(); err != nil {
		t.Error(err)
	}
}

// Labels say where a command runs, and what the workers do can be seen.
func TestLabelsAndStatus(t *testing.T) {
	t.Parallel()
	p := newPlace(t, "[command.\"echo there\"]\non = [\"fast\"]\n")
	p.say("local", `memory = "1GB"`, "cpus = 1", `labels = ["home", "fast"]`)
	p.expect(0, []string{"home fast", "0 of 1", "local was a worker already, and nothing has changed."}, "worker", "add", "local")
	p.say("local", `memory = "1GB"`, "cpus = 2", `labels = ["home", "a b"]`)
	p.expect(0, []string{"home fast", "0 of 1", filepath.Join(p.dir, config.FileName) + `: the worker local: "a b" cannot be the name or a label`}, "worker", "list")
	p.expect(unfinished, []string{`the worker local: "a b" cannot be`}, "echo", "there")
	p.say("local", `memory = "1GB"`, "cpus = 2", `disk = "3GB"`, `labels = ["home", "fast"]`)
	p.expect(0, []string{"home fast", "0 of 2", "KEEPS", "up to 3.0 GB", "The coordinator keeps 0.0 of 10.0 GB"}, "status")
	p.expect(0, []string{"there"}, "echo", "there")
	p.expect(0, []string{"here"}, "--on", "home", "echo", "here")
	p.expect(0, []string{"here"}, "--on", "local,"+runtime.GOARCH, "echo", "here")
	p.expect(unfinished, []string{"no worker is labeled gpu", "local (" + runtime.GOARCH + ", home, fast)"}, "run", "--on", "gpu", "--", "echo", "nowhere")
	p.expect(unfinished, []string{"not --memory", config.FileName}, "worker", "add", "local", "--memory", "1GB")
	p.expect(unfinished, []string{"is the name of the worker at local"}, "worker", "add", "worker.example.com", "--name", "local")

	// All the memory is taken, so the second one waits, and says for what.
	first, second := p.command("sh", "-c", "echo began; while [ ! -e /cache/go-on ]; do :; done"), p.command("echo", "second")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("5", "began")
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("6", "Waiting for other steps on local.")
	out := p.expect(0, []string{"1 of 2", "1.0 of 1.0 GB", "Task 6: Waiting for other steps on local.", "running the command"}, "status")
	if !regexp.MustCompile(`local +5 +.*[012]\.[0-9] / 1 +0\.0 / 1\.0 GB`).MatchString(out) {
		t.Errorf("the status does not say what task 5 uses:\n%s", out)
	}
	var data struct {
		Workers []api.Worker
		Tasks   []api.Task
	}
	if err := json.Unmarshal([]byte(p.expect(0, nil, "status", "--json")), &data); err != nil || len(data.Workers) != 1 || len(data.Tasks) != 6 {
		t.Errorf("as data: %+v, %v", data, err)
	} else if s := data.Workers[0].Steps; len(s) != 1 || s[0].Task != 5 || s[0].Now == nil || data.Workers[0].Load.Processors == 0 || data.Tasks[5].State != api.Waiting {
		t.Errorf("as data: %+v", data)
	}
	p.expect(unfinished, []string{"runs a step"}, "worker", "remove", "local")
	p.expect(unfinished, []string{"runs a step"}, "worker", "add", "local")
	p.expect(0, nil, "cancel", "5")
	_ = first.Wait()
	if err := second.Wait(); err != nil {
		t.Errorf("the second task ended with %v", err)
	}
}

// Uninstalling removes everything, on the workers too, although the coordinator does not run and
// a task has not ended. If a worker does not answer, nothing is lost.
func TestUninstall(t *testing.T) {
	t.Parallel()
	env, pids := fakeSSH(t)
	p := newPlaceOn(t, "worker.example.com", "", env...)
	c := p.command("sh", "-c", "echo began; sleep 100")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("1", "began")
	p.expect(unfinished, []string{"runs in a terminal"}, "uninstall", "--yes")
	p.stop(os.Kill)
	_ = c.Process.Kill()
	_ = c.Wait()
	away := filepath.Join(pids, "away")
	if err := os.WriteFile(away, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p.expect(unfinished, []string{"worker.example.com has to answer", "Host is down", "Nothing was deleted on this computer"}, "uninstall", "--yes")
	if err := os.Remove(away); err != nil {
		t.Fatal(err)
	}
	label := "label=tugg=" + p.installation()
	if len(askDocker("ps", "--all", "--quiet", "--filter", label)) == 0 {
		t.Error("the container is gone, although its worker did not answer")
	}
	p.expect(0, []string{"on worker.example.com is removed", p.dir}, "uninstall", "--yes")
	if _, err := os.Stat(p.dir); err == nil {
		t.Error("its directory is still there")
	}
	for _, list := range [][]string{{"ps", "--all"}, {"volume", "ls"}, {"images", "--all"}} {
		if left := askDocker(append(list, "--quiet", "--filter", label)...); len(left) > 0 {
			t.Errorf("docker %v still has %s", list, left)
		}
	}
	p.expect(0, []string{"nothing of tugg"}, "uninstall", "--yes")
}
