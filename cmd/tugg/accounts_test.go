package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Mac gets the accounts that it does not have, after the person at the terminal has agreed. The
// Mac, and what root does there, are imitated.
func TestAccountsOnAMac(t *testing.T) {
	t.Parallel()
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample"
	p, home := alone(t, map[string]string{
		"ssh": `
case "$*" in *"-G "*) echo "identityfile ~/.ssh/id_ed25519"; echo "identityfile ~/.ssh/none"; exit;; esac
while [ "$1" != -- ]; do shift; done
to=$2; shift 2
name=${to%@*}
case $to in
tugg*@*) if ! grep -q "` + key + `" "$HOME/users/$name/.ssh/authorized_keys" 2>/dev/null; then echo "$to: Permission denied (publickey)." >&2; exit 255; fi;;
*) name=me;;
esac
case "$*" in
"sh -s") read -r line
	case $line in
	"uname -sm") cat "$HOME/system";;
	"id -un"*) echo "$name"; cat "$HOME/users/$name/group.name" "$HOME/users/$name/shell";;
	*) echo "no running Docker was found" >&2; exit 1;;
	esac;;
sudo*) echo asked >> "$HOME/log"; sh -c "$*";;
*) echo "Host is down" >&2; exit 255;;
esac`,
		"ssh-add":     "exit 1",
		"ssh-keygen":  `[ "$1 $2 $3 $4 $5" = "-y -P  -f $HOME/.ssh/id_ed25519" ] && echo "` + key + ` me@example.com"`,
		"dseditgroup": `echo "group $*" >> "$HOME/log"`,
		"dscl": `
case "$*" in
*PrimaryGroupID*) echo "PrimaryGroupID: 777";;
*UserShell*) echo "$5" > "$HOME/users/${3#/Users/}/shell";;
esac`,
		"id":            `if [ "$1" = -g ]; then cat "$HOME/users/$2/group"; else [ -d "$HOME/users/$1" ]; fi`,
		"openssl":       "echo secret",
		"sysadminctl":   `echo "sysadminctl[1:2] Creating user record" >&2; [ -e "$HOME/broken" ] && exit; mkdir -p "$HOME/users/$2"; echo "$6" > "$HOME/users/$2/group"; echo tugg > "$HOME/users/$2/group.name"; echo "made $2 with the group $6" >> "$HOME/log"`,
		"createhomedir": "true",
		"sudo": `
if [ "$1" = -u ]; then HOME=$HOME/users/$2; export HOME; shift 3; fi
exec "$@"`,
	})
	system := filepath.Join(home, "system")
	if err := errors.Join(os.MkdirAll(filepath.Join(home, ".ssh"), 0o700), os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), nil, 0o600), os.WriteFile(system, []byte("Linux aarch64\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	add := []string{"worker", "add", "me@mac.example.com", "--macos", "2"}
	p.expect(unfinished, []string{"mac.example.com is no Mac with Apple silicon"}, add...)
	if err := os.WriteFile(system, []byte("Darwin arm64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.expect(unfinished, []string{"mac.example.com has no account tugg or tugg2 that lets your key in"}, add...)
	log := filepath.Join(home, "log")
	if out := p.atTerminal("n", add...); !strings.Contains(out, "tugg makes them now: tugg, tugg2") || !strings.Contains(out, "Go on?") || strings.Contains(out, "dseditgroup") {
		t.Errorf("it does not say in short what it will do:\n%s", out)
	}
	if out := p.atTerminal("s\nn", add...); !strings.Contains(out, "for name in tugg tugg2; do") || strings.Count(out, "Go on?") != 2 {
		t.Errorf("it does not show what runs:\n%s", out)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("it went on after a no")
	}
	// What the programs of macOS say is of use only when something went wrong.
	broken := filepath.Join(home, "broken")
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := p.atTerminal("y", add...); !strings.Contains(out, "The account tugg could not be made: sysadminctl[1:2] Creating user record") {
		t.Errorf("it does not say what went wrong:\n%s", out)
	}
	if err := errors.Join(os.Remove(broken), os.Remove(log)); err != nil {
		t.Fatal(err)
	}
	if out := p.atTerminal("y", add...); !strings.Contains(out, "Host is down") || strings.Contains(out, "Creating user record") { // the coordinator tries to connect
		t.Errorf("it does not go on, or says too much:\n%s", out)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"made tugg with the group 777", "made tugg2 with the group 777", "group -o edit -a tugg2 -t user com.apple.access_ssh"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("it did not do %q:\n%s", want, b)
		}
	}
	keys := filepath.Join(home, "users", "tugg2", ".ssh", "authorized_keys")
	if b, err := os.ReadFile(keys); err != nil || string(b) != key+"\n" {
		t.Errorf("the account lets in %q, %v", b, err)
	}
	// Now they are there, and nothing is asked.
	p.expect(unfinished, []string{"Host is down"}, add...)
	if b, err := os.ReadFile(log); err != nil || strings.Count(string(b), "asked") != 1 {
		t.Errorf("it made them again: %s, %v", b, err)
	}
	// One whose shell reads what a step has left is made right.
	shell := filepath.Join(home, "users", "tugg2", "shell")
	if err := os.WriteFile(shell, []byte("/bin/zsh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := p.atTerminal("y", add...); !strings.Contains(out, "tugg makes them now: tugg2.") || !strings.Contains(out, "Host is down") {
		t.Errorf("it does not mind the shell:\n%s", out)
	}
	if b, err := os.ReadFile(shell); err != nil || string(b) != "/bin/sh\n" {
		t.Errorf("the shell is %q, %v", b, err)
	}
	// An account with this name that is somebody else's stays as it is.
	group := filepath.Join(home, "users", "tugg", "group.name")
	if err := os.WriteFile(group, []byte("staff\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.expect(unfinished, []string{"the account tugg on mac.example.com was not made by tugg"}, add...)
	if err := os.WriteFile(group, []byte("tugg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Join(home, "users", "tugg3"), 0o700), os.WriteFile(filepath.Join(home, "users", "tugg3", "group"), []byte("20\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	add[len(add)-1] = "3"
	if out := p.atTerminal("y", add...); !strings.Contains(out, "The account tugg3 was not made by tugg") {
		t.Errorf("it takes the account of somebody else:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "users", "tugg3", ".ssh")); err == nil {
		t.Error("something was placed under the account of somebody else")
	}
	add[len(add)-1] = "9"
	p.expect(unfinished, []string{"from 1 to 8"}, add...)
}

func TestHowManyAccounts(t *testing.T) {
	for line, want := range map[string]int{
		"mac": 0, "mac --macos": usualAccounts, "--macos mac": usualAccounts, "mac --macos --name x": usualAccounts,
		"mac --macos 2": 2, "--macos 2 mac": 2, "mac --macos=3": 3,
	} {
		if w, err := newWorker(strings.Fields(line)); err != nil || w.accounts != want || w.Address != "mac" || w.Macs || w.agreed {
			t.Errorf("%s: %+v, %v", line, w, err)
		}
	}
	for _, line := range []string{"mac --macos 0", "mac --macos 9", "mac --macos=x", "mac --macos=", "mac --yes", "mac --macos --yes"} {
		if w, err := newWorker(strings.Fields(line)); err == nil {
			t.Errorf("%s: %+v", line, w)
		}
	}
	if w, err := newWorker(strings.Fields("mac --macos --macos-machine --yes")); err != nil || w.Address != "mac" || !w.Macs || !w.agreed || w.accounts != usualAccounts {
		t.Errorf("with machines, it is %+v, %v", w, err)
	}
}
