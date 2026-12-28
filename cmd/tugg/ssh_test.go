package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// This program is also the ssh of these tests, when it is started under that name. It knows
// what tugg asks of ssh: to run a command, to forward a socket, and to share a connection. The
// other machine is this one.
func init() {
	if filepath.Base(os.Args[0]) != "ssh" {
		return
	}
	fail := func(a ...any) {
		fmt.Fprintln(os.Stderr, a...)
		os.Exit(255)
	}
	pids := os.Getenv("TUGG_TEST_SSH_PIDS")
	if err := os.WriteFile(filepath.Join(pids, strconv.Itoa(os.Getpid())), nil, 0o600); err != nil {
		fail(err)
	}
	if _, err := os.Stat(filepath.Join(pids, "away")); err == nil {
		fail("ssh: connect to host worker.example.com port 22: Host is down")
	}
	at := func(prefix string) string {
		for _, a := range os.Args {
			if value, ok := strings.CutPrefix(a, prefix); ok {
				return value
			}
		}
		return ""
	}
	if i := slices.Index(os.Args, "-L"); i >= 0 {
		here, there, _ := strings.Cut(os.Args[i+1], ":")
		l, err := net.Listen("unix", here)
		if err != nil {
			fail(err)
		}
		go forward(l, there)
	}
	switch shared := at("ControlPath="); at("ControlMaster=") {
	case "yes":
		if _, err := net.Listen("unix", shared); err != nil {
			fail(err)
		}
	case "no":
		if _, err := os.Stat(shared); err != nil && shared != "none" {
			fail(err)
		}
	}
	rest := os.Args[slices.Index(os.Args, "--")+2:]
	c := exec.Command("sh", "-c", strings.Join(rest, " "))
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if slices.Equal(rest, []string{"sh", "-s"}) && os.Getenv("TUGG_TEST_SSH_COMMAND") != "" { // it is asked for its Docker
		c = exec.Command("echo", "command docker system dial-stdio")
		c.Stdout = os.Stdout
	}
	if err := c.Run(); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func forward(l net.Listener, there string) {
	for {
		near, err := l.Accept()
		if err != nil {
			os.Exit(255)
		}
		go func() {
			defer near.Close()
			if os.Getenv("TUGG_TEST_SSH_ALONE") != "" { // the server forwards nothing, and says so now
				return
			}
			far, err := net.Dial("unix", there)
			if err != nil {
				return
			}
			defer far.Close()
			go func() {
				io.Copy(far, near)
				far.(*net.UnixConn).CloseWrite()
			}()
			io.Copy(near, far)
		}()
	}
}

// fakeSSH returns what has to be in the environment for the ssh of these tests to be found, and
// the directory in which each writes its number. A file "away" there makes the worker unreachable.
func fakeSSH(t *testing.T) (env []string, pids string) {
	t.Helper()
	bin, pids := t.TempDir(), t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "ssh")); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TUGG_TEST_SSH_PIDS=" + pids}, pids
}

// cut kills every ssh that runs.
func cut(t *testing.T, pids string) (n int) {
	t.Helper()
	all, err := os.ReadDir(pids)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range all {
		pid, err := strconv.Atoi(one.Name())
		if err != nil {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			n++
		}
		os.Remove(filepath.Join(pids, one.Name()))
	}
	return n
}

// The connection to the worker breaks again and again, and at last the worker is away for a
// while. The step runs once, and its log is whole.
func TestAConnectionThatBreaks(t *testing.T) {
	t.Parallel()
	env, pids := fakeSSH(t)
	p := newPlaceOn(t, "worker.example.com", "", env...)
	p.expect(0, nil, "true") // makes the environment

	const seconds = 12
	c := p.command("sh", "-c", fmt.Sprintf("echo start >> /cache/starts; for i in $(seq %d); do echo line $i; sleep 0.1; done; cat /cache/starts; exit 6", seconds*10))
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("2", "line 1")
	cuts := 0
	for range 7 {
		time.Sleep(700 * time.Millisecond)
		cuts += cut(t, pids)
	}
	away := filepath.Join(pids, "away")
	if err := os.WriteFile(away, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cut(t, pids)
	time.Sleep(4 * time.Second)
	p.expect(0, []string{"has not answered since", "Host is down"}, "worker", "list")
	if err := os.Remove(away); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	// A coordinator that is killed does not leave its connection open.
	p.stop(os.Kill)
	for try := 0; running(t, pids) > 0; try++ {
		if try == 250 {
			t.Fatal("a killed coordinator leaves its connection open")
		}
		time.Sleep(20 * time.Millisecond)
	}
	p.start()
	if cuts < 4 {
		t.Errorf("the connection was cut only %d times", cuts)
	}
	var want strings.Builder
	for i := range seconds * 10 {
		fmt.Fprintf(&want, "line %d\n", i+1)
	}
	want.WriteString("start\n") // once
	var got strings.Builder
	for line := range strings.Lines(out.String()) {
		if !strings.HasPrefix(line, "tugg:") {
			got.WriteString(line)
		}
	}
	if c.ProcessState.ExitCode() != 6 || got.String() != want.String() {
		t.Errorf("it ended with %d after %d cuts:\n%s", c.ProcessState.ExitCode(), cuts, out.String())
	}
	for _, text := range []string{"does not answer: ssh: connect to host", "answers again"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("nothing said %q:\n%s", text, out.String())
		}
	}
}

// A worker whose Docker is reached only through a command, because it does not forward sockets.
func TestThroughACommand(t *testing.T) {
	t.Parallel()
	env, pids := fakeSSH(t)
	p := newPlaceOn(t, "me@worker.example.com:2222", "[command.big]\nrun = \"head -c 3000000 /dev/zero > big; sleep 1; echo made\"\noutputs = [\"big\"]\n", append(env, "TUGG_TEST_SSH_COMMAND=1")...)
	p.expect(0, []string{"made", "Files brought back: 1", "big succeeded on worker.example.com"}, "big")
	if info, err := os.Stat(filepath.Join(p.project, "big")); err != nil || info.Size() != 3000000 {
		t.Errorf("the output is %v, %v", info, err)
	}
	c := p.command("sh", "-c", "for i in 1 2 3 4 5 6; do echo line $i; sleep 0.5; done")
	var out strings.Builder
	c.Stdout = &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	p.waitFor("2", "line 2")
	cut(t, pids)
	if err := c.Wait(); err != nil || out.String() != "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\n" {
		t.Errorf("after a cut it ended with %v:\n%s", err, out.String())
	}
}

// An SSH server can refuse to forward sockets, which is noticed when one is used.
func TestAServerThatForwardsNothing(t *testing.T) {
	t.Parallel()
	env, _ := fakeSSH(t)
	p := newPlaceOn(t, "worker.example.com", "", append(env, "TUGG_TEST_SSH_ALONE=1")...)
	p.expect(0, []string{"hello", "echo hello succeeded on worker.example.com"}, "echo", "hello")
}

// atTerminal runs tugg for a person at a terminal, who gives one answer, and returns what they see.
func (p *place) atTerminal(answer string, args ...string) string {
	p.t.Helper()
	c := p.command(append([]string{"-q", "/dev/null", p.program}, args...)...)
	if runtime.GOOS == "linux" {
		c = p.command("-qec", p.program+" "+strings.Join(args, " "), "/dev/null")
	}
	var err error
	if c.Path, err = exec.LookPath("script"); err != nil {
		p.t.Skip("there is no script, which gives a program a terminal")
	}
	in, err := c.StdinPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		p.t.Fatal(err)
	}
	time.Sleep(time.Second) // script passes on what comes when the program is there
	fmt.Fprintln(in, answer)
	_ = c.Wait() // on some systems it does not pass on the exit code
	in.Close()
	return out.String()
}

// alone returns a coordinator without workers. If there are scripts, they take the place of its
// programs, and it has a home directory of its own.
func alone(t *testing.T, programs map[string]string) (p *place, home string) {
	t.Helper()
	to, err := program()
	if to == "" || err != nil && strings.TrimSpace(err.Error()) != "" {
		t.Fatalf("building tugg: %v", err)
	}
	dir, err := os.MkdirTemp("", "tugg") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	home, bin := t.TempDir(), t.TempDir()
	for name, script := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p = &place{t: t, program: to, dir: dir, project: t.TempDir(), env: append(os.Environ(), "TUGG_DIR="+dir)}
	if len(programs) > 0 {
		p.env = append(p.env, "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"))
	}
	p.start()
	t.Cleanup(func() { p.stop(os.Interrupt) })
	return p, home
}

// When ssh wants a password, a person at a terminal can have ssh-copy-id end that, and tugg goes on
// with adding the worker. Without one, tugg says what ssh says.
func TestAWorkerThatAsks(t *testing.T) {
	t.Parallel()
	p, home := alone(t, map[string]string{
		"ssh":         "if [ -e $HOME/introduced ]; then echo 'Host is down' >&2; else echo 'me@worker.example.com: Permission denied (publickey,password).' >&2; fi; exit 255",
		"ssh-add":     "exit 1", // it has no key
		"ssh-keygen":  "echo \"made a key with $*\" >> $HOME/log",
		"ssh-copy-id": "echo copied it with $* >> $HOME/log; touch $HOME/introduced",
	})
	add := []string{"worker", "add", "me@worker.example.com:2222"}
	if out := p.expect(unfinished, []string{"Permission denied (publickey,password)"}, add...); strings.Contains(out, "Go on?") {
		t.Errorf("without a terminal it asks:\n%s", out)
	}
	key := filepath.Join(home, ".ssh", "id_ed25519")
	log := filepath.Join(home, "log")
	if err := errors.Join(os.Mkdir(filepath.Dir(key), 0o700), os.WriteFile(key, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if out := p.atTerminal("y", add...); !strings.Contains(out, "without the public part") {
		t.Errorf("a key without its public part is not noticed:\n%s", out)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if out := p.atTerminal("n", add...); !strings.Contains(out, "Go on?") {
		t.Errorf("at a terminal it does not ask:\n%s", out)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("it went on after a no")
	}
	if out := p.atTerminal("y", add...); !strings.Contains(out, "Host is down") {
		t.Errorf("it does not try again:\n%s", out)
	}
	want := "made a key with -q -t ed25519 -N  -f " + key + "\ncopied it with -p 2222 me@worker.example.com\n"
	if b, err := os.ReadFile(log); err != nil || string(b) != want {
		t.Errorf("it did %q, %v; want %q", b, err, want)
	}
}
