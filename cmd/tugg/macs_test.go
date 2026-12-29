package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/ssh"
)

func TestWhatIsSaidAboutPreparing(t *testing.T) {
	const gb = 1 << 30
	for name, c := range map[string]struct {
		is     site.Preparation
		has    []string
		hasNot string
	}{
		"the first time":  {site.Preparation{Newest: "27.3-26D1", Fetch: 24 * gb, Needs: 58 * gb, Free: 100 * gb}, []string{"fetches 24 GB", "needs 58 GB", "100 GB are free", "a macOS of their own on mac"}, "replaces"},
		"it broke off":    {site.Preparation{Newest: "27.3-26D1", Needs: 34 * gb, Free: 100 * gb}, []string{"has come from Apple already", "needs 34 GB"}, "fetches"},
		"a newer one":     {site.Preparation{Has: "27.2-26C1", Newest: "27.3-26D1", Fetch: 24 * gb, Needs: 58 * gb, Free: 100 * gb}, []string{"is 27.2-26C1, and Apple offers 27.3-26D1"}, "their own"},
		"smaller, please": {site.Preparation{Has: "27.3-26D1", Lacks: "a reason", Newest: "27.3-26D1", Needs: 10 * gb, Free: 100 * gb}, []string{"a reason", "few minutes"}, "GB"},
	} {
		text := plans(c.is, "mac")
		for _, one := range c.has {
			if !strings.Contains(text, one) {
				t.Errorf("%s: it does not say %q: %s", name, one, text)
			}
		}
		if strings.Contains(text, c.hasNot) {
			t.Errorf("%s: it says %q: %s", name, c.hasNot, text)
		}
	}
}

func TestNewsOnATerminal(t *testing.T) {
	news := []site.News{{Text: "1%", Passing: true}, {Text: "2%", Passing: true}, {Text: "Done."}, {Text: "3%", Passing: true}, {}}
	for terminal, want := range map[bool]string{
		true:  "\r\x1b[K1%\r\x1b[K2%\r\x1b[KDone.\n\r\x1b[K3%\r\x1b[K",
		false: "Done.\n",
	} {
		var text strings.Builder
		show := teller(terminal, func(s string) { text.WriteString(s) })
		for _, n := range news {
			show(n)
		}
		if text.String() != want {
			t.Errorf("on a terminal %t: %q", terminal, text.String())
		}
	}
}

func TestStatusOfAMac(t *testing.T) {
	w := api.Worker{Images: []string{"macos:27.3-26D1,xcode:27.2-27B52"}, Accounts: []string{"tugg@mac", "tugg2@mac"}, Macs: []string{"macos:27.2-26C1,tools:27.2,machine,sip"}, Note: "A note."}
	if got := runs(w); got != "containers, macOS, macOS VMs" {
		t.Errorf("it runs %s", got)
	}
	if got := strings.Join(aboutMac(w), "\n"); got != "macOS 27.3 with Xcode 27.2, steps at once on macOS: 2\nmacOS 27.2 without Xcode in VMs, for commands that change it. A note." {
		t.Errorf("it is said: %s", got)
	}
	if got := runs(api.Worker{NoContainers: true, Macs: w.Macs}); got != "macOS VMs" {
		t.Errorf("it runs %s", got)
	}
}

// A project whose commands change macOS, from the command line to the result.
func TestAProjectThatChangesMacOS(t *testing.T) {
	at, system, ok := strings.Cut(os.Getenv("TUGG_TEST_MACHINES"), ":")
	if !ok {
		t.Skip("TUGG_TEST_MACHINES names no Mac with a prepared macOS for machines")
	}
	p, _ := alone(t, nil)
	mac := ssh.Host(at)
	p.write("lock", "version 1\n")
	const environment = `
[environment]
system = "macos"
changes-system = true
caches = ["build", "~/Library/Caches/tool"]
[[environment.install]]
run = "sudo sh -c 'echo installed > /usr/local/tool'; cat lock | sudo tee -a /usr/local/tool"
files = ["lock"]
[command.change]
run = "cat /usr/local/tool && sudo route -n add -net 198.51.100.0/24 127.0.0.1 && sudo touch /Library/changed && mkdir -p build && echo kept | tee build/x > ~/Library/Caches/tool/x && uname > out"
outputs = ["out"]
[command.again]
run = "cat build/x ~/Library/Caches/tool/x; ls /Library/changed"
[command.closed]
run = "curl -m 5 https://www.apple.com"
network = false
`
	p.write("tugg.toml", environment)
	if text, err := exec.Command("git", "-C", p.project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	folder := ".tugg/" + p.installation() + site.Machines
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if text, err := ssh.Script(ctx, at, `mkdir -p "$HOME/`+folder+`" && cp -Rc "$HOME/`+system+`" "$HOME/`+folder+`/system"`); err != nil {
		t.Fatal(text, err)
	}
	defer func() {
		if out, code := p.tugg("worker", "remove", mac); code != 0 {
			t.Errorf("removing the worker: %s", out)
		}
		if text, err := ssh.Script(context.Background(), at, `ls -d "$HOME/`+folder+`" 2>/dev/null || echo gone`); err != nil || strings.TrimSpace(text) != "gone" {
			t.Errorf("on the Mac is still %s, %v", text, err)
		}
	}()
	p.expect(0, []string{"is ready for machines on " + mac, "macOS VMs", "in VMs, for commands that change it"}, "worker", "add", at, "--macos-machine")
	p.expect(0, []string{"Making the environment, 1 of 1", "installed", "version 1", "Files brought back: 1.", "change succeeded on " + mac}, "change")
	if b, err := os.ReadFile(filepath.Join(p.project, "out")); err != nil || string(b) != "Darwin\n" {
		t.Errorf("brought back was %q, %v", b, err)
	}
	// The caches are there again, and what was changed in the system is not.
	if out := p.expect(1, []string{"kept\nkept\n", "No such file", "exit code 1"}, "again"); strings.Contains(out, "Making the environment") {
		t.Errorf("the environment was made again:\n%s", out)
	}
	p.expect(6, []string{"Could not resolve host"}, "closed")
	// Two run at once.
	first := p.command("sh", "-c", "sleep 30; echo first")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- first.Wait() }()
	time.Sleep(2 * time.Second)
	p.expect(0, []string{"second"}, "sh", "-c", "echo second")
	select {
	case err := <-ended:
		t.Errorf("the second one has waited for the first, which ended with %v", err)
	default:
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
	p.write("tugg.toml", strings.Replace(environment, "caches", "sip = true\ncaches", 1))
	p.expect(0, []string{"Making the environment", "status: enabled"}, "csrutil", "status")
}
