package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// This program is also the ssh of these tests, when it is started under that name. It knows
// what tugg asks of ssh: to run a script, and to forward a socket. The other machine is this one.
func init() {
	if filepath.Base(os.Args[0]) != "ssh" {
		return
	}
	pids := os.Getenv("TUGG_TEST_SSH_PIDS")
	if err := os.WriteFile(filepath.Join(pids, strconv.Itoa(os.Getpid())), nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(255)
	}
	if _, err := os.Stat(filepath.Join(pids, "away")); err == nil {
		fmt.Fprintln(os.Stderr, "ssh: connect to host worker.example.com port 22: Host is down")
		os.Exit(255)
	}
	i := slices.Index(os.Args, "-L")
	if i < 0 {
		c := exec.Command("sh", "-s")
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		if c.Run() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	go func() { // what cat does on the other machine
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	here, there, _ := strings.Cut(os.Args[i+1], ":")
	l, err := net.Listen("unix", here)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(255)
	}
	for {
		near, err := l.Accept()
		if err != nil {
			os.Exit(255)
		}
		go func() {
			defer near.Close()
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
