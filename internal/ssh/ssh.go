// Package ssh reaches other machines with the system's ssh, so the names, keys and jump hosts
// that its user has set up work as they are.
package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// What ssh is told each time. It must not ask questions, and it has to notice when the other
// machine is gone: after 45 seconds without an answer.
var options = []string{
	"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=30", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
	"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "LogLevel=ERROR",
}

// The name must not look like an option of ssh.
var host = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@:-]*$`)

func check(name string) error {
	if !host.MatchString(name) {
		return fmt.Errorf("%q is not the name of a machine", name)
	}
	return nil
}

// Script runs a shell script on another machine and returns what it writes.
func Script(ctx context.Context, name, script string) (string, error) {
	if err := check(name); err != nil {
		return "", err
	}
	c := exec.CommandContext(ctx, "ssh", append(options, "--", name, "sh", "-s")...)
	c.Stdin = strings.NewReader(script)
	var out, complaint bytes.Buffer
	c.Stdout, c.Stderr = &out, &complaint
	if err := c.Run(); err != nil {
		return "", explain(err, complaint.String())
	}
	return out.String(), nil
}

func explain(err error, complaint string) error {
	if text := strings.TrimSpace(complaint); text != "" {
		return errors.New(text)
	}
	return err
}

// Forward connects a Unix socket of another machine to one here, which it makes in a directory.
// The context is for making the connection, which then lasts until stop is called.
func Forward(ctx context.Context, name, remote, dir string) (socket string, stop func(), err error) {
	if err := check(name); err != nil {
		return "", nil, err
	}
	own, err := os.MkdirTemp(dir, "")
	if err != nil {
		return "", nil, err
	}
	socket = filepath.Join(own, "s")
	args := append([]string{"-o", "ExitOnForwardFailure=yes", "-L", socket + ":" + remote}, options...)
	// ssh lasts as long as its command, and cat as long as its input, which the system closes
	// when this process ends in whichever way. With -N, ssh would outlive a coordinator that
	// was killed.
	c := exec.Command("ssh", append(args, "--", name, "cat")...)
	var complaint bytes.Buffer
	c.Stderr = &complaint
	if _, err := c.StdinPipe(); err != nil {
		return "", nil, errors.Join(err, os.RemoveAll(own))
	}
	if err := c.Start(); err != nil {
		return "", nil, errors.Join(err, os.RemoveAll(own))
	}
	gone := make(chan struct{})
	var ending error
	go func() { ending = c.Wait(); close(gone) }()
	stop = func() {
		_ = c.Process.Kill() // it may have ended by itself
		<-gone
		os.RemoveAll(own)
	}
	for {
		conn, err := net.Dial("unix", socket)
		if err == nil {
			conn.Close()
			return socket, stop, nil
		}
		select {
		case <-gone:
			stop()
			return "", nil, explain(ending, complaint.String())
		case <-ctx.Done():
			stop()
			return "", nil, fmt.Errorf("no answer from %s: %w", name, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}
