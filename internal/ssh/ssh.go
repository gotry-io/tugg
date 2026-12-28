// Package ssh reaches other machines with the system's ssh, so the names, keys and jump hosts
// that its user has set up work as they are.
package ssh

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// What ssh is told each time. It must not ask questions, and it has to notice when the other
// machine is gone: after 45 seconds without an answer.
var options = []string{
	"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=30", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
	"-o", "LogLevel=ERROR",
}

var alone = []string{"-o", "ControlMaster=no", "-o", "ControlPath=none"}

var (
	// It must not look like an option of ssh.
	address = regexp.MustCompile(`^(ssh://)?[A-Za-z0-9_\[][A-Za-z0-9_.@:%\[\]-]*$`)
	port    = regexp.MustCompile(`^[^:]+:[0-9]+$`)
	word    = regexp.MustCompile(`^[A-Za-z0-9_.:/-]+$`)
)

// destination checks an address, and returns it as ssh wants it: a name from its settings, a
// host name or an IP address, with "user@" before it. With a port after it, it is written as a URL.
func destination(to string) (string, error) {
	if !address.MatchString(to) {
		return "", fmt.Errorf("%q is not the address of a machine", to)
	}
	if port.MatchString(to) {
		return "ssh://" + to, nil
	}
	return to, nil
}

// Host is the part of an address that names the machine.
func Host(to string) string {
	to, url := strings.CutPrefix(to, "ssh://")
	if i := strings.LastIndex(to, "@"); i >= 0 {
		to = to[i+1:]
	}
	if inside, rest, ok := strings.Cut(strings.TrimPrefix(to, "["), "]"); ok && (rest == "" || rest[0] == ':') {
		return inside
	}
	if url || port.MatchString(to) {
		to, _, _ = strings.Cut(to, ":")
	}
	return to
}

// As is the address of another account on the same machine.
func As(user, to string) string {
	to, url := strings.CutPrefix(to, "ssh://")
	if to = user + "@" + to[strings.LastIndex(to, "@")+1:]; url {
		return "ssh://" + to
	}
	return to
}

// Script runs a shell script on another machine and returns what it writes.
func Script(ctx context.Context, to, script string) (string, error) {
	to, err := destination(to)
	if err != nil {
		return "", err
	}
	c := exec.CommandContext(ctx, "ssh", append(append(options, alone...), "--", to, "sh", "-s")...)
	c.Stdin = strings.NewReader(script)
	var out, complaint bytes.Buffer
	c.Stdout, c.Stderr = &out, &complaint
	if err := c.Run(); err != nil {
		why := explain(err, complaint.String())
		if failed(err) { // for most, this is the first time that they give the address
			why = fmt.Errorf("%w\nssh has to reach it without asking anything. Try it by hand: ssh %s", why, to)
		}
		return "", why
	}
	return out.String(), nil
}

// failed says whether it was ssh itself that failed, and not what it runs.
func failed(err error) bool {
	var end *exec.ExitError
	return errors.As(err, &end) && end.ExitCode() == 255
}

// Asks says whether an error is over when a person has answered what ssh asks: for a password, or
// whether an unknown machine is the right one. That a known machine has another key now is a
// warning, and nothing to be answered in passing.
func Asks(err error) bool {
	text := err.Error()
	if strings.Contains(text, "Host key verification failed") {
		return !strings.Contains(text, "IDENTIFICATION HAS CHANGED")
	}
	_, ways, denied := strings.Cut(text, "Permission denied (")
	ways, _, _ = strings.Cut(ways, ")")
	return denied && (strings.Contains(ways, "password") || strings.Contains(ways, "keyboard-interactive"))
}

// Denied says whether another machine did not let the user in.
func Denied(err error) bool { return strings.Contains(err.Error(), "Permission denied (") }

var publicKey = regexp.MustCompile(`^(?:ssh|ecdsa|sk)-[A-Za-z0-9@.-]+ [A-Za-z0-9+/=]+`)

// Keys are the public parts of the keys that ssh uses for an address without asking: those in files
// that have no passphrase, and those that its agent has.
func Keys(ctx context.Context, to string) (keys []string, err error) {
	if to, err = destination(to); err != nil {
		return nil, err
	}
	settings, err := exec.CommandContext(ctx, "ssh", "-G", "--", to).Output()
	if err != nil {
		return nil, fmt.Errorf("asking ssh for its settings: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	add := func(out []byte) {
		for line := range strings.Lines(string(out)) {
			if key := publicKey.FindString(line); key != "" && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	agent := true
	for line := range strings.Lines(string(settings)) {
		switch name, value, _ := strings.Cut(strings.TrimSpace(line), " "); name {
		case "identityfile":
			if below, ok := strings.CutPrefix(value, "~/"); ok {
				value = filepath.Join(home, below)
			}
			if _, err := os.Stat(value); err == nil {
				out, _ := exec.CommandContext(ctx, "ssh-keygen", "-y", "-P", "", "-f", value).Output() // nothing, if it has a passphrase
				add(out)
			}
		case "identityagent":
			agent = value != "none"
		}
	}
	if agent {
		out, _ := exec.CommandContext(ctx, "ssh-add", "-L").Output() // nothing, if there is no agent
		add(out)
	}
	return keys, nil
}

// AtTerminal is a command on another machine for the person at the terminal of this one.
func AtTerminal(ctx context.Context, to, command string) (*exec.Cmd, error) {
	to, err := destination(to)
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, "ssh", slices.Concat([]string{"-t", "-o", "LogLevel=ERROR"}, alone, []string{"--", to, command})...), nil
}

// Introduce is the command that puts the user's public key on another machine, after which ssh
// asks nothing there. It asks the person at the terminal, and nobody else sees the answers.
func Introduce(ctx context.Context, to string) (*exec.Cmd, error) {
	to, err := destination(to)
	if err != nil {
		return nil, err
	}
	var args []string
	if strings.HasPrefix(to, "ssh://") { // which ssh-copy-id does not know
		at, err := url.Parse(to)
		if err != nil {
			return nil, err
		}
		if to = at.Hostname(); at.User != nil {
			to = at.User.Username() + "@" + to
		}
		if at.Port() != "" {
			args = []string{"-p", at.Port()}
		}
	}
	return exec.CommandContext(ctx, "ssh-copy-id", append(args, to)...), nil
}

// explain says why an ssh ended.
func explain(err error, complaint string) error {
	switch text := strings.TrimSpace(complaint); {
	case text != "":
		return errors.New(text)
	case err == nil:
		return errors.New("ssh ended by itself")
	case failed(err): // the other side has closed the connection, which ssh does not count as an error
		return errors.New("ssh ended without saying why")
	}
	return err
}

// A Route leads to something on the other machine: a Unix socket, or a command whose input and
// output are a connection. Without either, the connection is for Command.
type Route struct {
	Socket  string
	Command []string
}

// A Connection is one ssh that lasts.
type Connection struct {
	to      string
	route   Route
	own     string // the directory of its sockets
	command *exec.Cmd
	gone    chan struct{}
	why     error // set before gone is closed

	asking  sync.Mutex
	in      io.WriteCloser
	out     io.Closer
	answers chan string
}

func (c *Connection) here() string   { return filepath.Join(c.own, "s") } // where the other machine's socket is on this one
func (c *Connection) shared() string { return filepath.Join(c.own, "m") } // through which other ssh use this connection

// Connect connects to another machine. The context is for that, and the connection lasts until
// it is closed. The script, one line without single quotes, is what Ask runs.
func Connect(ctx context.Context, to string, route Route, script, dir string) (*Connection, error) {
	to, err := destination(to)
	if err != nil {
		return nil, err
	}
	for _, w := range route.Command {
		if !word.MatchString(w) {
			return nil, fmt.Errorf("%q cannot be a part of a command", w)
		}
	}
	own, err := os.MkdirTemp(dir, "")
	if err != nil {
		return nil, err
	}
	c := &Connection{to: to, route: route, own: own, gone: make(chan struct{}), answers: make(chan string, 1)}
	args, ready := append([]string{"-o", "ExitOnForwardFailure=yes", "-L", c.here() + ":" + route.Socket}, alone...), c.here()
	if route.Socket == "" {
		args, ready = []string{"-o", "ControlMaster=yes", "-o", "ControlPath=" + c.shared()}, c.shared()
	}
	// ssh lasts as long as its command, and that as long as its input, which the system closes
	// when this process ends in whichever way. With -N, ssh would outlive a coordinator that
	// was killed.
	c.command = exec.Command("ssh", append(append(args, options...), "--", to, "exec sh -c 'while read -r x; do "+script+"; done'")...)
	var complaint bytes.Buffer
	c.command.Stderr, c.command.WaitDelay = &complaint, time.Second
	in, err := c.command.StdinPipe()
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(own))
	}
	out, err := c.command.StdoutPipe()
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(own))
	}
	if err := c.command.Start(); err != nil {
		return nil, errors.Join(err, os.RemoveAll(own))
	}
	c.in, c.out = in, out
	go func() {
		for lines := bufio.NewScanner(out); lines.Scan(); {
			select {
			case <-c.answers: // nobody waited for the last one
			default:
			}
			c.answers <- lines.Text()
		}
		c.why = explain(c.command.Wait(), complaint.String())
		close(c.gone)
	}()
	for {
		conn, err := net.Dial("unix", ready)
		if err == nil {
			conn.Close()
			return c, nil
		}
		select {
		case <-c.gone:
			c.Close()
			return nil, c.why
		case <-ctx.Done():
			c.Close()
			return nil, fmt.Errorf("no answer from %s: %w", Host(to), ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Close ends the connection, and with it everything that uses it.
func (c *Connection) Close() {
	_ = c.command.Process.Kill() // it may have ended by itself
	c.in.Close()
	c.out.Close() // what ssh has started, such as a jump command, can still have it
	<-c.gone
	os.RemoveAll(c.own)
}

// Ask runs the script once more and returns the line it writes.
func (c *Connection) Ask(ctx context.Context) (string, error) {
	c.asking.Lock()
	defer c.asking.Unlock()
	select {
	case <-c.answers: // to a question that was given up
	default:
	}
	_, _ = io.WriteString(c.in, "\n") // if this fails, the connection is gone, and that says why
	select {
	case line := <-c.answers:
		return line, nil
	case <-c.gone:
		return "", fmt.Errorf("the connection broke: %w", c.why)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Dial makes a connection to where the route leads.
func (c *Connection) Dial(ctx context.Context) (net.Conn, error) {
	if len(c.route.Command) == 0 {
		var d net.Dialer
		return d.DialContext(ctx, "unix", c.here())
	}
	return Through("ssh", c.through(c.route.Command...)...)
}

// Command prepares a script for the shell of the other machine, on a connection without a socket. It
// is one line without single quotes.
func (c *Connection) Command(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, "ssh", c.through(shell(script))...)
}

// Through runs a script like Command, and returns the other end of its input and output.
func (c *Connection) Through(script string) (net.Conn, error) {
	return Through("ssh", c.through(shell(script))...)
}

func shell(script string) string { return "exec sh -c '" + script + "'" }

func (c *Connection) through(command ...string) []string {
	return slices.Concat([]string{"-o", "ControlMaster=no", "-o", "ControlPath=" + c.shared()}, options, []string{"--", c.to}, command)
}

// Through starts a command and returns the other end of its input and output.
func Through(name string, args ...string) (net.Conn, error) {
	syscall.ForkLock.RLock()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(pair[0])
		syscall.CloseOnExec(pair[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	ours, theirs := os.NewFile(uintptr(pair[0]), "ours"), os.NewFile(uintptr(pair[1]), "theirs")
	defer ours.Close() // the connection has a copy
	defer theirs.Close()
	conn, err := net.FileConn(ours)
	if err != nil {
		return nil, err
	}
	c := exec.Command(name, args...)
	c.Stdin, c.Stdout = theirs, theirs
	if err := c.Start(); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	ended := make(chan struct{})
	go func() { _ = c.Wait(); close(ended) }() // whoever reads from it notices the end
	return &pipe{conn, c, ended}, nil
}

// A pipe is a command as a connection.
type pipe struct {
	net.Conn
	command *exec.Cmd
	ended   chan struct{}
}

// CloseWrite tells the command that nothing more comes.
func (p *pipe) CloseWrite() error { return p.Conn.(*net.UnixConn).CloseWrite() }

func (p *pipe) Close() error {
	err := p.Conn.Close()
	go func() {
		select {
		case <-p.ended:
		case <-time.After(time.Second): // it had the time to end by itself
			_ = p.command.Process.Kill()
		}
	}()
	return err
}
