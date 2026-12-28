package runner

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

// StartDocker starts a Docker, which writes to a file, and returns when it answers at its socket.
// ended gets the error with which it ends.
func StartDocker(docker *exec.Cmd, socket, log string, within time.Duration) (ended <-chan error, err error) {
	to, err := os.Create(log)
	if err != nil {
		return nil, err
	}
	defer to.Close()
	docker.Stdout, docker.Stderr = to, to
	if err := docker.Start(); err != nil {
		return nil, err
	}
	end := make(chan error, 1)
	go func() { end <- docker.Wait() }()
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if answers(socket) {
			return end, nil
		}
		select {
		case err := <-end:
			return nil, fmt.Errorf("it has ended: %w: %s", err, LastWords(log))
		default:
		}
		if time.Since(began) > within {
			return nil, errors.Join(fmt.Errorf("it does not answer within %v: %s", within, LastWords(log)), docker.Process.Kill())
		}
	}
}

func answers(socket string) bool {
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	if conn.SetDeadline(time.Now().Add(5*time.Second)) != nil {
		return false
	}
	if _, err := io.WriteString(conn, "GET /_ping HTTP/1.0\r\n\r\n"); err != nil {
		return false
	}
	line, _ := bufio.NewReader(conn).ReadString('\n')
	return strings.Contains(line, " 200 ")
}

// LastWords is the end of what a program has written to a file.
func LastWords(name string) string {
	const most = 2000
	b, _ := os.ReadFile(name)
	return strings.TrimSpace(string(b[max(0, len(b)-most):]))
}
