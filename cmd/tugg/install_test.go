package main

import (
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// The install script fetches what make release has made, and installs nothing else.
func TestInstall(t *testing.T) {
	t.Parallel()
	if to, err := program(); to == "" { // so that two do not build the runners at the same time
		t.Fatal(err)
	}
	for _, file := range []string{"Makefile", "packaging/install.sh", "packaging/licenses.sh"} { // or Go would give the last result after a change
		if _, err := os.ReadFile(filepath.Join("..", "..", file)); err != nil {
			t.Fatal(err)
		}
	}
	out, home := t.TempDir(), t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.FileServer(http.Dir(out))}
	go func() { _ = server.Serve(l) }()
	defer server.Close()
	target := runtime.GOOS + "/" + runtime.GOARCH
	release := func(version string) {
		t.Helper()
		c := exec.Command("make", "-s", "-C", "../..", "-o", "runners", "release", "VERSION="+version, "BASE=http://"+l.Addr().String(), "OUT="+out, "TARGETS="+target)
		if text, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, text)
		}
	}
	release("1.2.3")
	install := func() (string, error) {
		c := exec.Command("sh", "-c", "curl -fsSL http://"+l.Addr().String()+"/install.sh | sh")
		c.Env = append(os.Environ(), "HOME="+home)
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // without a terminal, it does not go on to the setup
		text, err := c.CombinedOutput()
		return string(text), err
	}
	installed := filepath.Join(home, ".local", "bin", "tugg")
	text, err := install()
	if err != nil || !strings.Contains(text, "Next: "+installed+" setup") || !strings.Contains(text, "is not in your PATH") {
		t.Errorf("installing it: %v\n%s", err, text)
	}
	if version, err := exec.Command(installed, "--version").Output(); err != nil || string(version) != "tugg 1.2.3\n" {
		t.Errorf("it is %q, %v", version, err)
	}
	// An archive that is not the one of the release is not installed, and the old program stays.
	archive := filepath.Join(out, "tugg-1.2.3-"+strings.ReplaceAll(target, "/", "-")+".tar.gz")
	if err := os.WriteFile(archive, []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, err := install(); err == nil || !strings.Contains(text, "does not match the checksum") {
		t.Errorf("a wrong archive: %v\n%s", err, text)
	}
	all, err := os.ReadDir(filepath.Dir(installed))
	if err != nil || len(all) != 1 {
		t.Errorf("its directory has %v, %v", all, err)
	}
	if err := exec.Command(installed, "--version").Run(); err != nil {
		t.Errorf("the old program is damaged: %v", err)
	}
	run := func(program string, args ...string) (string, error) {
		c := exec.Command(program, args...)
		c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		text, err := c.CombinedOutput()
		return string(text), err
	}
	// Without anybody to ask, a setup is no success.
	if text, err := run(installed, "setup"); err == nil || !strings.Contains(text, "--yes agrees beforehand") || exists(filepath.Join(home, ".tugg")) {
		t.Errorf("a setup that nobody has agreed to: %v\n%s", err, text)
	}

	// Upgrading replaces a program that the script has placed, when there is another version.
	build := func(to, version string) {
		t.Helper()
		c := exec.Command("go", "build", "-ldflags", "-X main.version="+version+" -X main.website=http://"+l.Addr().String(), "-o", to, ".")
		if text, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, text)
		}
	}
	elsewhere := filepath.Join(t.TempDir(), "tugg")
	build(elsewhere, "1.2.3")
	if text, err := run(elsewhere, "upgrade"); err == nil || !strings.Contains(text, "not placed by the install script") {
		t.Errorf("upgrading one that is elsewhere: %v\n%s", err, text)
	}
	build(installed, "1.2.3")
	if text, err := run(installed, "upgrade"); err != nil || !strings.Contains(text, "1.2.3 is the latest version") {
		t.Errorf("upgrading the latest one: %v\n%s", err, text)
	}
	release("1.2.4")
	if text, err := run(installed, "upgrade"); err != nil || strings.Contains(text, "setup") {
		t.Errorf("upgrading: %v\n%s", err, text)
	}
	if version, err := run(installed, "--version"); err != nil || version != "tugg 1.2.4\n" {
		t.Errorf("after upgrading it is %q, %v", version, err)
	}
	build(installed, "1.2.3")
	if err := os.WriteFile(filepath.Join(out, "install.sh"), []byte("<html>not found</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, err := run(installed, "upgrade"); err == nil || !strings.Contains(text, "is not an install script of tugg") {
		t.Errorf("upgrading with something else: %v\n%s", err, text)
	}

	// Uninstalling removes the program where the script has put it.
	if text, err := run(installed, "uninstall", "--yes"); err != nil {
		t.Errorf("uninstalling it: %v\n%s", err, text)
	}
	if exists(installed) {
		t.Error("the program is still there")
	}
}

// A project without a tugg.toml gets one that says what tugg has found, and only one time.
func TestInit(t *testing.T) {
	to, err := program()
	if to == "" || err != nil && strings.TrimSpace(err.Error()) != "" {
		t.Fatalf("building tugg: %v", err)
	}
	project := t.TempDir()
	var options []string
	run := func(dir string, want int, says ...string) {
		t.Helper()
		c := exec.Command(to, append([]string{"init"}, options...)...)
		c.Dir = dir
		out, _ := c.CombinedOutput()
		for _, text := range says {
			if !strings.Contains(string(out), text) || c.ProcessState.ExitCode() != want {
				t.Errorf("in %s it ended with %d and did not say %q:\n%s", dir, c.ProcessState.ExitCode(), text, out)
			}
		}
	}
	put := func(name, text string) {
		t.Helper()
		name = filepath.Join(project, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	run(project, unfinished, "not in a Git repository")
	if text, err := exec.Command("git", "-C", project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	put("sub/main.c", "")
	run(project, unfinished, "none of the project's files says which language it uses")
	put("go.mod", "module x\n\ngo 1.27\n")
	put("tugg.toml", "on = [\"arm64\"]\n")
	run(project, 0, "Go 1.27 (go.mod)", "Add this to", "image = \"golang:1.27\"")
	if err := os.Remove(filepath.Join(project, "tugg.toml")); err != nil {
		t.Fatal(err)
	}
	run(filepath.Join(project, "sub"), 0, "Go 1.27 (go.mod)", "counts from now on")
	if b, err := os.ReadFile(filepath.Join(project, "tugg.toml")); err != nil || !strings.Contains(string(b), "image = \"golang:1.27\"") {
		t.Errorf("it wrote %q, %v", b, err)
	}
	run(project, unfinished, "names an environment already")

	// One for its user alone begins with that of the project.
	options = []string{"--local"}
	own := filepath.Join(project, ".git", "tugg.toml")
	run(filepath.Join(project, "sub"), 0, "begins as a copy", ".git/tugg.toml now")
	if b, err := os.ReadFile(own); err != nil || !strings.Contains(string(b), "image = \"golang:1.27\"") {
		t.Errorf("the user's own is %q, %v", b, err)
	}
	run(project, unfinished, "exists already")
	put("sub/tugg.toml", "[environment]\nimage = \"x\"\n")
	run(filepath.Join(project, "sub"), unfinished, "not one")
	if err := errors.Join(os.Remove(own), os.Remove(filepath.Join(project, "tugg.toml"))); err != nil {
		t.Fatal(err)
	}
	run(project, 0, "Go 1.27 (go.mod)", ".git/tugg.toml now")
	if err := errors.Join(os.Remove(own), os.Remove(filepath.Join(project, "go.mod"))); err != nil {
		t.Fatal(err)
	}
	run(project, unfinished, "none of the project's files says", "For you alone, it is")
	options = []string{"--global"}
	run(project, unfinished, "only --local")
}
