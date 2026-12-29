package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

const image = "probe" // it has this program and nothing else

// containers starts some. The image for them is made here, so no registry is needed.
func containers(args []string) error {
	for _, what := range []string{"compose", "buildx"} {
		if _, err := docker(nil, what, "version"); err != nil {
			return err
		}
	}
	if have, err := docker(nil, "images", "--all", "--quiet"); err != nil || have != "" {
		return errors.Join(err, fmt.Errorf("there are images already: %q", have))
	}
	r, w := io.Pipe()
	go func() { w.CloseWithError(pack(w)) }()
	if _, err := docker(r, "import", "-", image); err != nil {
		return err
	}
	switch args[0] {
	case "use":
		if err := os.Mkdir("out", 0o777); err != nil {
			return err
		}
		here, err := os.Getwd()
		if err != nil {
			return err
		}
		if _, err := docker(nil, "run", "--rm", "--volume", here+"/out:/data", image, "/probe", "inside", "write", "/data/inside"); err != nil {
			return err
		}
		if _, err := docker(nil, "run", "--detach", "--publish", "8123:9", image, "/probe", "inside", "serve", ":9"); err != nil {
			return err
		}
		return hear("127.0.0.1:8123")
	case "leave":
		_, err := docker(nil, "run", "--detach", image, "/probe", "sleep")
		return err
	case "send":
		_, err := docker(nil, "run", "--rm", image, "/probe", "network", "udp")
		return err
	case "eat":
		_, err := docker(nil, "run", "--memory", args[1], image, "/probe", "eat", "all")
		var end *exec.ExitError
		if errors.As(err, &end) {
			fmt.Println("ended with", end.ExitCode())
			return nil
		}
		return err
	case "limit":
		return probe("limit", nil)
	case "rights":
		return rights()
	}
	return fmt.Errorf("unknown: %s", args[0])
}

func docker(in io.Reader, args ...string) (string, error) {
	c := exec.Command("docker", args...)
	var complaint strings.Builder
	c.Stdin, c.Stderr = in, &complaint
	out, err := c.Output()
	if err != nil {
		err = fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, complaint.String())
	}
	return strings.TrimSpace(string(out)), err
}

func pack(to io.Writer) error {
	program, err := os.ReadFile(self())
	if err != nil {
		return err
	}
	w := tar.NewWriter(to)
	if err := w.WriteHeader(&tar.Header{Name: "probe", Mode: 0o755, Size: int64(len(program)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = w.Write(program)
	return errors.Join(err, w.Close())
}

func hear(address string) error {
	for began := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			b, err := io.ReadAll(conn)
			if string(b) == "hello" {
				return nil
			}
			fmt.Println("heard", string(b), err)
		}
		if time.Since(began) > 10*time.Second {
			return fmt.Errorf("nothing is heard from %s: %w", address, err)
		}
	}
}

// inside is what such a container does.
func inside(args []string) error {
	switch args[0] {
	case "write":
		return os.WriteFile(args[1], []byte("written by a container"), 0o666)
	case "serve":
		l, err := net.Listen("tcp", args[1])
		if err != nil {
			return err
		}
		for {
			c, err := l.Accept()
			if err != nil {
				return err
			}
			_, _ = io.WriteString(c, "hello") // whoever hears nothing says so
			c.Close()
		}
	}
	return fmt.Errorf("unknown: %s", args[0])
}
