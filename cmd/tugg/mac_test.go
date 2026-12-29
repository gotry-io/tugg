package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/project"
	"github.com/gotry-io/tugg/internal/ssh"
)

// What a project says for macOS arrives in the request.
func TestRequestForMacOS(t *testing.T) {
	root := t.TempDir()
	if text, err := exec.Command("git", "-C", root, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	request := func(text string) api.Request {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "tugg.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := project.Find(root)
		if err != nil {
			t.Fatal(err)
		}
		r, err := (&command{}).request(p, root, []string{"make"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	const mac = "[environment]\nsystem = \"macos\"\n"
	if r := request(mac); r.Environment.System != "macos" || r.Environment.Image != "macos" || !r.Settings.Offline || len(r.Step.Outside) > 0 {
		t.Errorf("without Xcode, it asks for %+v, %+v", r.Environment, r.Settings)
	}
	r := request(mac + "xcode = \"27.2\"\noutside-sandbox = [\"/usr/sbin/sshd\"]\n[command.make]\nnetwork = true")
	if r.Environment.Image != "xcode:27.2" || r.Settings.Offline || len(r.Step.Outside) != 1 {
		t.Errorf("with Xcode, it asks for %+v, %+v", r.Environment, r.Settings)
	}
	if r := request(mac + "xcode = \"newest\""); r.Environment.Image != "xcode" {
		t.Errorf("for the newest Xcode, it asks for %+v", r.Environment)
	}
	r = request(mac + "changes-system = true")
	if r.Environment.System != "macos-machine" || r.Environment.Image != "macos" || r.Settings.Offline {
		t.Errorf("for a macOS of its own, it asks for %+v, %+v", r.Environment, r.Settings)
	}
	r = request(mac + "changes-system = true\nsip = true\nxcode = \"27.2\"\n[command.make]\nnetwork = false")
	if r.Environment.Image != "xcode:27.2,sip" || !r.Settings.Offline {
		t.Errorf("for one with its protection, it asks for %+v, %+v", r.Environment, r.Settings)
	}
	if r := request("[environment]\nimage = \"x\""); r.Environment.System != "" || r.Environment.Image != "x" || r.Settings.Offline || r.Step.Containers {
		t.Errorf("a container is asked for with %+v, %+v", r.Environment, r.Settings)
	}
	if r := request("[environment]\nimage = \"x\"\ncontainers = true"); !r.Step.Containers {
		t.Error("a Docker is not asked for")
	}
}

// A project on a real Mac, from the command line to the result.
func TestAProjectOnAMac(t *testing.T) {
	at := os.Getenv("TUGG_TEST_MAC")
	if at == "" {
		t.Skip("TUGG_TEST_MAC names no account of tugg's on a Mac")
	}
	p, _ := alone(t, nil)
	mac := ssh.Host(at)
	p.write("lock", "version 1\n")
	p.write("hello.c", "#include <stdio.h>\nint main(void) { puts(\"hello from a Mac\"); return 0; }\n")
	const environment = `
[environment]
system = "macos"
caches = [".build", "~/Library/Caches/tool"]
[[environment.install]]
run = "mkdir -p ~/bin && cp lock ~/bin/tool"
files = ["lock"]
[command."make hello"]
run = "mkdir -p .build && clang hello.c -o hello && ./hello && cat ~/bin/tool"
outputs = ["hello"]
[command.again]
run = "cat .build/x ~/Library/Caches/tool/x"
`
	p.write("tugg.toml", environment)
	if text, err := exec.Command("git", "-C", p.project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	defer func() {
		if out, code := p.tugg("worker", "remove", mac); code != 0 || !strings.Contains(out, "sysadminctl -deleteUser tugg") {
			t.Errorf("removing the worker: %s", out)
		}
	}()
	p.say(mac, `memory = "2GB"`, "cpus = 2")
	p.expect(0, []string{"macOS", "steps at once on macOS: 1"}, "worker", "add", mac, "--macos", "1")
	p.expect(0, []string{"Making the environment, 1 of 1", "hello from a Mac", "version 1", "Files brought back: 1.", "make hello succeeded on " + mac}, "make", "hello")
	if _, err := os.Stat(filepath.Join(p.project, "hello")); err != nil {
		t.Error(err)
	}
	p.expect(3, []string{"Darwin", "exit code 3"}, "sh", "-c", "uname; exit 3")
	p.expect(0, nil, "sh", "-c", "mkdir -p .build && echo kept | tee .build/x > ~/Library/Caches/tool/x")
	if out := p.expect(0, []string{"kept\nkept\n"}, "again"); strings.Contains(out, "Making the environment") {
		t.Errorf("the environment was made again:\n%s", out)
	}
	// Two at once take turns, because there is one account.
	first := p.command("sh", "-c", "sleep 3; echo first")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	p.expect(0, []string{"Waiting for other steps on " + mac, "second"}, "sh", "-c", "echo second")
	if err := first.Wait(); err != nil {
		t.Error(err)
	}
	p.expect(0, []string{mac + ": macOS "}, "status")
	p.write("tugg.toml", strings.Replace(environment, "caches", "xcode = \"1.0\"\ncaches", 1))
	p.expect(unfinished, []string{"Xcode 1.0"}, "true")
}
