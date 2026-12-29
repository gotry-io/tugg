package runner

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestFrames(t *testing.T) {
	var b bytes.Buffer
	var mu sync.Mutex
	long := strings.Repeat("x", 2*FrameText+7)
	for kind, text := range []string{FrameOutput: "one", FrameError: long, FrameUse: "{}"} {
		if n, err := (framed{&mu, &b, byte(kind)}).Write([]byte(text)); n != len(text) || err != nil {
			t.Fatal(n, err)
		}
	}
	whole := b.Len()
	b.Write(Frame(FrameEnd, nil))
	b.WriteString("what comes after the end")

	read := func(b []byte) (map[byte]string, error) {
		got := map[byte]string{}
		err := ReadFrames(bytes.NewReader(b), func(kind byte, text []byte) error {
			if len(text) > FrameText {
				t.Errorf("a frame has %d bytes", len(text))
			}
			got[kind] += string(text)
			return nil
		})
		return got, err
	}
	if got, err := read(b.Bytes()); err != nil || got[FrameOutput] != "one" || got[FrameError] != long || got[FrameUse] != "{}" {
		t.Errorf("%v, and %d frames came back", err, len(got))
	}
	for _, n := range []int{0, 3, FrameHead, whole - 1, whole} {
		if _, err := read(b.Bytes()[:n]); !errors.Is(err, ErrBroken) {
			t.Errorf("after %d bytes it broke off, and the error is %v", n, err)
		}
	}
	if _, err := read(Frame(9, nil)); err == nil {
		t.Error("a frame that nobody writes was read")
	}
	if n := WholeFrames(b.Bytes()[:whole-1]); n >= whole-1 || n < 2*FrameText || WholeFrames(b.Bytes()[:whole]) != whole {
		t.Errorf("without the last byte, %d of %d bytes are whole frames", n, whole)
	}
	stop := errors.New("stop")
	if err := ReadFrames(&b, func(byte, []byte) error { return stop }); err != stop {
		t.Errorf("the reader wanted no more, and the error is %v", err)
	}
}

// A step goes on into a machine and its record comes back, all through the places on the Mac.
func TestRelay(t *testing.T) {
	mac, machine := places(t), places(t)
	c := contents{"a": "one", "b": "one", "c": "two"}
	if _, err := Read(mac); err == nil {
		t.Error("there is no step, and it was read")
	}
	if _, err := deliver(mac, c.step(), nil, c.open); err != nil {
		t.Fatal(err)
	}
	step, err := Read(mac)
	if err != nil || len(step.Files) != 3 {
		t.Fatal(step, err)
	}
	if bad, err := Damaged(mac, step); len(bad) != 0 || err != nil {
		t.Errorf("damaged are %q, %v", bad, err)
	}
	if err := Claim(mac); err != nil {
		t.Error(err)
	}
	if err := Claim(mac); err == nil {
		t.Error("an attempt was begun twice")
	}

	here, there := net.Pipe()
	received := make(chan error, 1)
	go func() { received <- Receive(machine, there, there); there.Close() }()
	if _, err := Pass(mac, step, here); err != nil {
		t.Error(err)
	}
	here.Close()
	if err := <-received; err != nil {
		t.Error(err)
	}
	if bad, err := Damaged(machine, step); len(bad) != 0 || err != nil {
		t.Errorf("in the machine, damaged are %q, %v", bad, err)
	}

	send := func() *bytes.Buffer {
		var b bytes.Buffer
		if err := Send(machine, &b); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	if end, err := Bring(mac, send()); end != nil || err != nil {
		t.Errorf("nothing was recorded, and %+v came back, %v", end, err)
	}
	if err := os.MkdirAll(machine.outputs(), 0o755); err != nil {
		t.Fatal(err)
	}
	sum, size, err := keep(machine.outputs(), strings.NewReader("made there"), true)
	if err != nil {
		t.Fatal(err)
	}
	want := &Ending{Exit: 3, Outputs: []File{{Path: "out", Sum: sum, Size: size}}}
	if err := errors.Join(Note(machine, NetworkAlone(true)), Record(machine, want)); err != nil {
		t.Fatal(err)
	}
	whole := send()
	if end, err := Bring(mac, io.LimitReader(bytes.NewReader(whole.Bytes()), int64(whole.Len()-1))); end != nil || err == nil {
		t.Errorf("the last byte was missing, and %+v came back, %v", end, err)
	}
	if _, err := os.Stat(mac.ending()); err == nil {
		t.Error("a record that did not arrive whole is there")
	}
	if end, err := Bring(mac, whole); err != nil || end == nil || end.Exit != 3 {
		t.Errorf("%+v came back, %v", end, err)
	}
	if text, err := os.ReadFile(filepath.Join(mac.outputs(), sum)); string(text) != "made there" {
		t.Errorf("the output is %q, %v", text, err)
	}
	if n := NetworkAlone(true); !n.Used() || NetworkAlone(false).Used() {
		t.Errorf("an open network is %+v", n)
	}

	one := c.step().Files[0].Sum
	if err := os.WriteFile(mac.blob(one), []byte("eno"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(mac.blob(c.step().Files[2].Sum)); err != nil {
		t.Fatal(err)
	}
	all := []string{one, c.step().Files[2].Sum}
	slices.Sort(all)
	if bad, err := Damaged(mac, step); !slices.Equal(bad, all) || err != nil {
		t.Errorf("damaged are %q, %v; want %q", bad, err, all)
	}
}
