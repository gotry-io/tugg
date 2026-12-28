package relay

import (
	"bytes"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// pair returns the two ends of a connection that can end in one direction.
func pair(t *testing.T) (one, other *net.UnixConn) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []net.Conn{a, b} {
		t.Cleanup(func() { c.Close() })
		if err := c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	return a.(*net.UnixConn), b.(*net.UnixConn)
}

// between connects two ends as the Mac and its machine do. What lies between them ends both directions at once.
func between(t *testing.T) (asks, answers *net.UnixConn, middle net.Conn) {
	t.Helper()
	asks, near := pair(t)
	far, answers := pair(t)
	here, there := net.Pipe()
	go Pass(near, here)
	go Pass(far, there)
	return asks, answers, here
}

func TestOneDirectionEndsBeforeTheOther(t *testing.T) {
	asks, answers, _ := between(t)
	question := bytes.Repeat([]byte("a question"), 50_000)
	go func() {
		_, _ = asks.Write(question)
		_ = asks.CloseWrite()
	}()
	got, err := io.ReadAll(answers)
	if err != nil || !bytes.Equal(got, question) {
		t.Fatalf("%d of %d bytes arrived: %v", len(got), len(question), err)
	}
	if _, err := answers.Write([]byte("an answer")); err != nil {
		t.Fatal(err)
	}
	answers.Close()
	if got, err := io.ReadAll(asks); err != nil || string(got) != "an answer" {
		t.Errorf("the answer is %q, %v", got, err)
	}
}

// What was cut off must not look like something that has ended.
func TestTheMiddleBreaks(t *testing.T) {
	asks, answers, middle := between(t)
	if _, err := asks.Write([]byte("half")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(answers, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	middle.Close()
	for _, end := range []net.Conn{asks, answers} { // both learn of it, and nobody waits for ever
		if _, err := io.Copy(io.Discard, end); errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		if _, err := end.Write(bytes.Repeat([]byte("x"), 1<<20)); err == nil {
			t.Error("one end can still be written to")
		}
	}
}

func TestNotABlock(t *testing.T) {
	near, far := pair(t)
	if receive(near, bytes.NewReader([]byte{0xff, 0, 0, 0, 1})) == nil {
		t.Error("a block of 4 GB was accepted")
	}
	if err := receive(near, bytes.NewReader([]byte{0, 0, 0, 3, 'a'})); err == nil {
		t.Error("half a block was accepted")
	}
	far.Close()
}
