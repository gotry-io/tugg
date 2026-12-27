package main

import (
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
	release := exec.Command("make", "-s", "-C", "../..", "-o", "runners", "release", "VERSION=1.2.3", "BASE=http://"+l.Addr().String(), "OUT="+out, "TARGETS="+target)
	if text, err := release.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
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
	// Uninstalling removes the program where the script has put it.
	c := exec.Command(installed, "uninstall", "--yes")
	c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	if text, err := c.CombinedOutput(); err != nil {
		t.Errorf("uninstalling it: %v\n%s", err, text)
	}
	if exists(installed) {
		t.Error("the program is still there")
	}
}
