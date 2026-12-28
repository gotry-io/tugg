package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/ssh"
)

const (
	mostAccounts  = 8
	usualAccounts = 4                // more than a Mac has memory for, most of the time, and an idle one takes 20 MB of its disk
	knownWithin   = 15 * time.Second // the time that a Mac takes to let a new account in
)

// makeAccounts is a shell script for root on a Mac. It takes the names of the accounts and the keys
// that they let in. An account of a person is left alone. What is in its home directory is written
// by the account itself, because root would follow a link that a step has left there.
//
// The password is random and nobody learns it. The group "staff", which each new account is in
// otherwise, may read much of what is in the home directories of others. The usual shell, zsh, runs
// what is in ~/.zshenv each time that tugg does something there, and a step could have written that.
// sh reads no such file.
//
// The programs of macOS write a lot also when all is well, so that is shown only when something fails.
const makeAccounts = `set -eu
cd /
refuse() { echo "$1" >&2; exit 1; }
quietly() { said=$("$@" 2>&1) || refuse "$1 did not succeed: $said"; }
dseditgroup -o read tugg >/dev/null 2>&1 || quietly dseditgroup -o create -r tugg tugg
group=$(dscl . -read /Groups/tugg PrimaryGroupID)
group=${group##* }
[ "$group" -gt 500 ] || refuse "The group tugg has the number $group, which belongs to the system."
for name in %s; do
	if ! id "$name" >/dev/null 2>&1; then
		quietly sysadminctl -addUser "$name" -fullName "$name" -GID "$group" -shell /bin/sh -home "/Users/$name" -password "$(openssl rand -base64 30)"
		id "$name" >/dev/null 2>&1 || refuse "The account $name could not be made: $said"
		quietly dscl . -create "/Users/$name" IsHidden 1
		[ -d "/Users/$name" ] || quietly createhomedir -c -u "$name"
	fi
	[ "$(id -g "$name")" = "$group" ] || refuse "The account $name was not made by tugg, so nothing was changed in it."
	quietly dscl . -create "/Users/$name" UserShell /bin/sh
	for key in %s; do
		sudo -u "$name" -H sh -c "umask 077; cd; chmod 700 .; mkdir -p .ssh; grep -qF \"$key\" .ssh/authorized_keys 2>/dev/null || echo \"$key\" >> .ssh/authorized_keys"
	done
	if dseditgroup -o read com.apple.access_ssh >/dev/null 2>&1; then
		quietly dseditgroup -o edit -a "$name" -t user com.apple.access_ssh
	fi
done
`

// accountNames are those under which steps run on a Mac (docs/design/macos.md).
func accountNames(n int) []string {
	names := []string{"tugg"}
	for i := 2; i <= n; i++ {
		names = append(names, "tugg"+strconv.Itoa(i))
	}
	return names
}

// accounts returns the addresses of so many accounts for tugg on a Mac. Those that are not there are
// made, after the person at the terminal has agreed.
func (c *command) accounts(ctx context.Context, address string, n int) ([]string, error) {
	host := address
	if address == api.Local {
		host = "localhost"
	}
	system, err := ssh.Script(ctx, host, "uname -sm")
	switch {
	case err != nil && address == api.Local:
		return nil, fmt.Errorf("tugg reaches the accounts for macOS through ssh, also on this computer. It needs Remote Login in the system settings, and has to work without a question: %w", err)
	case err != nil && ssh.Asks(err):
		return nil, api.Asks{Reason: err}
	case err != nil:
		return nil, err
	case strings.TrimSpace(system) != "Darwin arm64":
		return nil, fmt.Errorf("%s is no Mac with Apple silicon, so no step can run on macOS there", ssh.Host(host))
	}
	var all, missing []string
	for _, name := range accountNames(n) {
		all = append(all, ssh.As(name, host))
		if ready, err := accountIsReady(ctx, name, host); err != nil && !ssh.Denied(err) {
			return nil, err
		} else if !ready {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return all, nil
	}
	if err := c.make(ctx, address, host, missing); err != nil {
		return nil, err
	}
	for _, name := range missing {
		for end := time.Now().Add(knownWithin); ; time.Sleep(time.Second) {
			ready, err := accountIsReady(ctx, name, host)
			if ready {
				break
			}
			if time.Now().After(end) || ctx.Err() != nil {
				return nil, errors.Join(fmt.Errorf("the account %s is there now, but steps cannot use it", name), err)
			}
		}
	}
	return all, nil
}

// accountIsReady says whether an account of tugg's lets the key in and is as makeAccounts makes it.
func accountIsReady(ctx context.Context, name, host string) (bool, error) {
	at := ssh.As(name, host)
	text, err := ssh.Script(ctx, at, `id -un; id -gn; echo "$SHELL"`)
	if err != nil {
		return false, err
	}
	who, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	group, shell, _ := strings.Cut(rest, "\n")
	switch {
	case who != name:
		return false, fmt.Errorf("ssh %s leads to the account %s", at, who)
	case group != "tugg":
		return false, fmt.Errorf("the account %s on %s was not made by tugg. Steps would empty its home directory, so tugg does not use it", name, ssh.Host(host))
	}
	return shell == "/bin/sh", nil
}

// make has an administrator of the Mac make accounts. sudo asks for the password at the terminal,
// and tugg does not see it.
func (c *command) make(ctx context.Context, address, host string, names []string) error {
	if !isatty.IsTerminal(os.Stdin.Fd()) {
		return fmt.Errorf("%s has no account %s that lets your key in and is ready for steps. Give this command in a terminal, and tugg makes it there with the password of an administrator", ssh.Host(host), strings.Join(names, " or "))
	}
	keys, err := ssh.Keys(ctx, ssh.As(names[0], host))
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errors.New("you have no key for ssh that works without a question. Make one with: ssh-keygen -t ed25519")
	}
	script := fmt.Sprintf(makeAccounts, strings.Join(names, " "), `"`+strings.Join(keys, `" "`)+`"`)
	making := exec.CommandContext(ctx, "sudo", "sh", "-c", script)
	if address != api.Local {
		if making, err = ssh.AtTerminal(ctx, host, "sudo sh -c '"+script+"'"); err != nil {
			return err
		}
	}
	fmt.Fprintf(c.out, `Steps on macOS run under accounts of their own on %s. tugg makes them now: %s.
They are no administrators, cannot read your files, and only your ssh key opens them.
macOS asks for the password of an administrator once. tugg does not see it.
`, ssh.Host(host), strings.Join(names, ", "))
	if yes, err := c.agreedTo(script); err != nil {
		return err
	} else if !yes {
		return exit(unfinished)
	}
	making.Stdin, making.Stdout, making.Stderr = os.Stdin, c.out, c.err
	if err := making.Run(); err != nil {
		return fmt.Errorf("the accounts could not be made: %w", err)
	}
	return nil
}

// stay says which accounts are left when a Mac is no worker any more. Without somebody at its
// screen, macOS can refuse to delete one.
func (c *command) stay(w api.Worker) {
	if len(w.Accounts) == 0 {
		return
	}
	c.say("%s still has the accounts that were made for tugg, and they are empty. To delete them, give this in the Terminal on that Mac:", w.Name)
	for _, at := range w.Accounts {
		name, _, _ := strings.Cut(strings.TrimPrefix(at, "ssh://"), "@")
		c.say("  sudo sysadminctl -deleteUser %s", name)
	}
}
