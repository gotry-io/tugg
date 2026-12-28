package ssh

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAddresses(t *testing.T) {
	for to, want := range map[string]struct{ ssh, host string }{
		"laptop":                       {"laptop", "laptop"},
		"laptop.example.com":           {"laptop.example.com", "laptop.example.com"},
		"me@192.0.2.7":                 {"me@192.0.2.7", "192.0.2.7"},
		"192.0.2.7:2222":               {"ssh://192.0.2.7:2222", "192.0.2.7"},
		"me@nas.example.com:2222":      {"ssh://me@nas.example.com:2222", "nas.example.com"},
		"ssh://me@nas.example.com:22":  {"ssh://me@nas.example.com:22", "nas.example.com"},
		"2001:db8::7":                  {"2001:db8::7", "2001:db8::7"},
		"me@2001:db8::7":               {"me@2001:db8::7", "2001:db8::7"},
		"ssh://me@[2001:db8::7]:2222":  {"ssh://me@[2001:db8::7]:2222", "2001:db8::7"},
		"-oProxyCommand=x":             {},
		"ssh://-oProxyCommand=x":       {},
		"a b":                          {},
		"a;b":                          {},
		"":                             {},
		"http://laptop.example.com/":   {},
		"laptop.example.com/directory": {},
	} {
		got, err := destination(to)
		if (err != nil) != (want.ssh == "") || got != want.ssh {
			t.Errorf("%q becomes %q, %v; want %q", to, got, err, want.ssh)
		}
		if err == nil && Host(to) != want.host {
			t.Errorf("%q names %q, want %q", to, Host(to), want.host)
		}
	}
}

func TestThrough(t *testing.T) {
	c, err := Through("cat")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, "there and back"); err != nil {
		t.Fatal(err)
	}
	if err := c.(*pipe).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(c); err != nil || string(b) != "there and back" {
		t.Errorf("got %q, %v", b, err)
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	// One that does not end by itself is ended.
	c, err = Through("sleep", "60")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	select {
	case <-c.(*pipe).ended:
	case <-time.After(10 * time.Second):
		t.Error("the command goes on")
	}
}

func TestWhyThereIsNoConnection(t *testing.T) {
	const byHand = "Try it by hand: ssh ssh://me@192.0.2.7:2222"
	for name, one := range map[string]struct{ ssh, connect, script string }{
		"it says why":     {"echo 'Host key verification failed.' >&2; exit 255", "Host key verification failed.", byHand},
		"it says nothing": {"exit 255", "ssh ended without saying why", byHand},
		"it just ends":    {"exit 0", "ssh ended by itself", ""}, // an account that may not run commands
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+one.ssh+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			c, err := Connect(t.Context(), "me@192.0.2.7:2222", Route{Socket: "/run/docker.sock"}, "echo", t.TempDir())
			if err == nil {
				t.Fatalf("no error, and the connection %v", c)
			}
			if err.Error() != one.connect {
				t.Errorf("connecting: %q", err)
			}
			_, err = Script(t.Context(), "me@192.0.2.7:2222", "true")
			if one.script == "" && err != nil || one.script != "" &&
				(err == nil || !strings.HasPrefix(err.Error(), one.connect) || !strings.HasSuffix(err.Error(), one.script)) {
				t.Errorf("a script: %v", err)
			}
		})
	}
}

func TestAsks(t *testing.T) {
	for text, want := range map[string]bool{
		"nas: me@192.0.2.7: Permission denied (publickey,password).":                      true,
		"me@192.0.2.7: Permission denied (publickey,keyboard-interactive).":               true,
		"me@192.0.2.7: Permission denied (publickey).":                                    false, // a password would not help
		"No ED25519 host key is known for 192.0.2.7.\nHost key verification failed.":      true,
		"WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!\nHost key verification failed.": false,
		"ssh: connect to host 192.0.2.7 port 22: Host is down":                            false,
		"cat: /run/password: Permission denied":                                           false,
	} {
		if Asks(errors.New(text)) != want {
			t.Errorf("%q: got %v", text, !want)
		}
	}
}

func TestIntroduce(t *testing.T) {
	for to, want := range map[string]string{
		"laptop":                      "ssh-copy-id laptop",
		"me@192.0.2.7:2222":           "ssh-copy-id -p 2222 me@192.0.2.7",
		"nas.example.com:22":          "ssh-copy-id -p 22 nas.example.com",
		"ssh://me@[2001:db8::7]:2222": "ssh-copy-id -p 2222 me@2001:db8::7",
		"ssh://nas.example.com":       "ssh-copy-id nas.example.com",
	} {
		if c, err := Introduce(t.Context(), to); err != nil || strings.Join(c.Args, " ") != want {
			t.Errorf("%q: got %v, %v; want %q", to, c, err, want)
		}
	}
	if c, err := Introduce(t.Context(), "-x"); err == nil {
		t.Errorf("an option is taken for a machine: %v", c)
	}
}

func TestAs(t *testing.T) {
	for to, want := range map[string]string{
		"mac": "tugg@mac", "me@mac.example.com:2222": "tugg@mac.example.com:2222", "2001:db8::7": "tugg@2001:db8::7",
		"ssh://me@[2001:db8::7]:2222": "ssh://tugg@[2001:db8::7]:2222", "ssh://mac:2222": "ssh://tugg@mac:2222",
	} {
		if got := As("tugg", to); got != want {
			t.Errorf("%s: got %s, want %s", to, got, want)
		}
	}
}
