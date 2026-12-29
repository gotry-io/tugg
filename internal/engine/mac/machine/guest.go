//go:build darwin && arm64

package machine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/gotry-io/tugg/internal/virtual/network"
	"github.com/gotry-io/tugg/internal/vz"
)

const (
	answerTime = 90 * time.Second       // for a machine of a step to start until it can be used
	dialTime   = 100 * time.Millisecond // for a try. A longer one waits longer and longer for lost packets
	greetTime  = 10 * time.Second
	offTime    = 30 * time.Second // to shut down
	portSSH    = 22
	complaint  = 2000 // bytes of what a command says when it fails
)

// A running is a machine that runs, with the connection to it.
type running struct {
	vm    *vz.Machine
	net   *network.Network
	shell *ssh.Client
	ctx   context.Context // ends with the machine, and its cause says why
	end   context.CancelCauseFunc
	off   chan struct{} // closed when the machine does not run any more
}

// errOff says that a machine has turned itself off.
var errOff = errors.New("the machine has shut down")

// start starts a machine in one of its ways, and it ends with the context. It gets a network of its own, from which
// nothing leaves if it is closed.
func start(ctx context.Context, c vz.Config, closed bool, way func(*vz.Machine) error) (*running, error) {
	card, ours, err := network.Card()
	if err != nil {
		return nil, err
	}
	n, err := network.New(closed)
	if err != nil {
		return nil, errors.Join(err, card.Close(), ours.Close())
	}
	c.Card, c.Address = card, network.Address
	vm, err := vz.New(c)
	if err == nil {
		err = way(vm)
	}
	if err != nil {
		return nil, errors.Join(err, card.Close(), ours.Close())
	}
	r := &running{vm: vm, net: n, off: make(chan struct{})}
	r.ctx, r.end = context.WithCancelCause(ctx)
	go func() { _ = n.Serve(r.ctx, ours) }()
	go func() {
		select {
		case why := <-vm.Ended():
			if why == nil {
				why = errOff
			}
			r.end(why)
		case <-r.ctx.Done():
			_ = vm.Stop() // it can have ended by itself just now
		}
		ours.Close()
		card.Close()
		close(r.off)
	}()
	return r, nil
}

// cut ends the machine at once, and returns when it does not run any more.
func (r *running) cut() {
	r.end(errors.New("the machine was ended"))
	<-r.off
}

// connect waits until the machine answers. Nobody else is at the other end of its network card, so it does not
// have to prove which one it is.
func (r *running) connect(limit time.Duration, how ...ssh.AuthMethod) error {
	ctx, cancel := context.WithTimeout(r.ctx, limit)
	defer cancel()
	config := &ssh.ClientConfig{User: guest.user, Auth: how, HostKeyCallback: ssh.InsecureIgnoreHostKey()}
	var last error
	for ; ctx.Err() == nil; time.Sleep(dialTime / 5) {
		try, done := context.WithTimeout(ctx, dialTime)
		conn, err := r.net.Dial(try, portSSH)
		done()
		if err != nil {
			last = cmp.Or(last, err)
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(greetTime))
		client, channels, requests, err := ssh.NewClientConn(conn, network.Machine, config)
		if err != nil {
			conn.Close()
			last = err
			continue
		}
		_ = conn.SetDeadline(time.Time{})
		r.shell = ssh.NewClient(client, channels, requests)
		context.AfterFunc(r.ctx, func() { r.shell.Close() })
		return nil
	}
	if r.ctx.Err() != nil {
		return context.Cause(r.ctx)
	}
	return fmt.Errorf("the machine has not answered for %v: %w", limit, last)
}

// A tail keeps the last bytes of what is written to it.
type tail struct{ bytes.Buffer }

func (t *tail) Write(b []byte) (int, error) {
	if over := t.Len() + len(b) - 2*complaint; over > 0 {
		t.Next(over)
	}
	return t.Buffer.Write(b)
}

// words are the last ones.
func (t *tail) words() string {
	b := t.Bytes()
	return strings.TrimSpace(string(b[max(0, len(b)-complaint):]))
}

// talk starts a command in the machine and speaks with it. What the command says about itself is the error if
// the conversation fails.
func (r *running) talk(limit time.Duration, command string, speak func(io.ReadWriter) error) error {
	ctx, cancel := context.WithTimeoutCause(r.ctx, limit, fmt.Errorf("the machine takes longer than %v", limit))
	defer cancel()
	s, err := r.shell.NewSession()
	if err != nil {
		return cmp.Or(context.Cause(r.ctx), err)
	}
	defer s.Close()
	defer context.AfterFunc(ctx, func() { s.Close() })()
	var said tail
	s.Stderr = &said
	in, err := s.StdinPipe()
	if err != nil {
		return err
	}
	out, err := s.StdoutPipe()
	if err != nil {
		return err
	}
	if err := s.Start(command); err != nil {
		return cmp.Or(context.Cause(ctx), err)
	}
	err = speak(struct {
		io.Reader
		io.Writer
	}{out, in})
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	in.Close()
	if err == nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, out)
	_ = s.Wait()
	if text := said.words(); text != "" {
		return errors.New(strings.TrimPrefix(text, "tugg: "))
	}
	return err
}

// root runs a script with all rights, and returns what it writes.
func (r *running) root(limit time.Duration, script string) (string, error) {
	const over = "\ntugg: it came to its end\n"
	var text string
	err := r.talk(limit, "exec sudo -n sh -s", func(conn io.ReadWriter) error {
		if _, err := io.WriteString(conn, "{\n"+script+"\n}; printf '"+strings.ReplaceAll(over, "\n", `\n`)+"'; exit\n"); err != nil {
			return err
		}
		b, err := io.ReadAll(conn)
		whole, ok := strings.CutSuffix(string(b), over)
		if err == nil && !ok {
			var said tail // some programs of Apple complain here
			_, _ = said.Write(b)
			err = fmt.Errorf("the script did not come to its end: %s", said.words())
		}
		text = strings.TrimSpace(whole)
		return err
	})
	return text, err
}

// put writes a program into the machine.
func (r *running) put(limit time.Duration, from, to string) error {
	program, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return r.talk(limit, "exec sudo -n sh -c "+quoted(fmt.Sprintf(`head -c %d > %[2]s && chmod 755 %[2]s && echo there`, len(program), to)), func(conn io.ReadWriter) error {
		if _, err := conn.Write(program); err != nil {
			return err
		}
		if b, err := io.ReadAll(conn); err != nil || strings.TrimSpace(string(b)) != "there" {
			return errors.Join(err, errors.New("the program did not arrive"))
		}
		return nil
	})
}

// shut has the machine shut down, and says whether it has. If it does not, it is ended.
func (r *running) shut() bool {
	go func() { _, _ = r.root(offTime, "shutdown -h now") }()
	select {
	case <-r.off:
	case <-time.After(offTime):
		r.cut()
	}
	return errors.Is(context.Cause(r.ctx), errOff)
}
