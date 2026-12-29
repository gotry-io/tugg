package runner

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// What a step on a Mac writes is kept in frames, and sent in them out of a machine of its own. A frame has a
// byte that says what it is, the length of its text in four bytes, and the text.
const (
	FrameEnd    = 0 // nothing comes after it
	FrameOutput = 1
	FrameError  = 2
	FrameUse    = 3 // what the step uses at the moment, see Now

	FrameHead = 5
	FrameText = 32 << 10 // at most
)

// ErrBroken says that frames ended without the last one.
var ErrBroken = errors.New("the log broke off")

// Frame makes a frame.
func Frame(kind byte, text []byte) []byte {
	b := make([]byte, FrameHead, FrameHead+len(text))
	b[0] = kind
	binary.BigEndian.PutUint32(b[1:], uint32(len(text)))
	return append(b, text...)
}

// WholeFrames is the length of the frames that are in b completely.
func WholeFrames(b []byte) (n int) {
	for len(b)-n >= FrameHead {
		next := n + FrameHead + int(binary.BigEndian.Uint32(b[n+1:]))
		if next > len(b) {
			break
		}
		n = next
	}
	return n
}

// ReadFrames passes on each frame until the last one has come.
func ReadFrames(r io.Reader, each func(kind byte, text []byte) error) error {
	in := bufio.NewReaderSize(r, FrameHead+FrameText)
	var head [FrameHead]byte
	for {
		if _, err := io.ReadFull(in, head[:]); err != nil {
			return errors.Join(ErrBroken, err)
		}
		if head[0] == FrameEnd {
			return nil
		}
		n := binary.BigEndian.Uint32(head[1:])
		if n > FrameText || head[0] > FrameUse {
			return errors.New("the log cannot be read")
		}
		text := make([]byte, n)
		if _, err := io.ReadFull(in, text); err != nil {
			return errors.Join(ErrBroken, err)
		}
		if err := each(head[0], text); err != nil {
			return err
		}
	}
}

// framed writes each text as frames of one kind. Several can write to the same place.
type framed struct {
	mu   *sync.Mutex
	to   io.Writer
	kind byte
}

func (f framed) Write(b []byte) (n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for n < len(b) {
		part := b[n:min(len(b), n+FrameText)]
		if _, err := f.to.Write(Frame(f.kind, part)); err != nil {
			return n, err
		}
		n += len(part)
	}
	return n, nil
}

// Now is what a step uses at the moment, as the text of a frame.
type Now struct {
	Memory    int64 `json:"memory"`
	Processor int64 `json:"processor"` // nanoseconds so far
}

// A Word is what the Mac tells the runner in a machine of its own again and again, as a line of JSON, since
// the machine cannot know it.
type Word struct {
	Free int64 `json:"free"` // bytes on the disk of the Mac
	Time int64 `json:"time"` // nanoseconds since 1970
}

func (w Word) String() string { return fmt.Sprintf("{\"free\":%d,\"time\":%d}\n", w.Free, w.Time) }
