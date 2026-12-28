// Package mac is the part of the sandbox engine that is on the Mac. The engine starts it anew over
// SSH for each operation, under an account that belongs to tugg. An attempt goes on in a process of
// its own, without a connection (docs/design/macos.md).
//
// Each operation begins with a line of JSON, the request, and is answered with another. What
// follows depends on the operation.
package mac

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"github.com/gotry-io/tugg/internal/engine"
)

// The operations.
const (
	Describe    = "describe"
	Resolve     = "resolve"
	Import      = "import" // after the answer comes the program, unless it is there; then another answer
	Talk        = "talk"   // after the answer, the input and output are those of the command
	Begin       = "begin"
	Follow      = "follow" // after the answer come frames
	OutOfMemory = "out-of-memory"
	Measure     = "measure"
	Limit       = "limit"
	Keep        = "keep"
	End         = "end"
	List        = "list"
	Remove      = "remove"
	supervise   = "supervise" // in the background, by Begin
)

// Helper comes before the checksum of this program in the name that it has on the Mac.
const Helper = "helper-"

// A Request says what to do. Each operation needs some of it.
type Request struct {
	ID          string          `json:"id,omitempty"` // of an attempt
	Environment string          `json:"environment,omitempty"`
	Image       string          `json:"image,omitempty"`
	Path        string          `json:"path,omitempty"`
	Size        int64           `json:"size,omitempty"`
	Sum         string          `json:"sum,omitempty"` // the checksum of the program
	From        int64           `json:"from,omitempty"`
	Item        *engine.Item    `json:"item,omitempty"`
	Talk        *engine.Talk    `json:"talk,omitempty"`
	Attempt     *engine.Attempt `json:"attempt,omitempty"`
	Memory      engine.Memory   `json:"memory,omitzero"`
}

// An Answer is what came of it.
type Answer struct {
	Problem string          `json:"problem,omitempty"`
	Kind    string          `json:"kind,omitempty"` // of the problem, if it is one that the engine names
	There   bool            `json:"there,omitempty"`
	Yes     bool            `json:"yes,omitempty"`
	Machine *engine.Machine `json:"machine,omitempty"`
	Image   *engine.Image   `json:"image,omitempty"`
	Use     *engine.Use     `json:"use,omitempty"`
	Items   []engine.Item   `json:"items,omitempty"`
}

var kinds = map[string]error{"unknown": engine.ErrUnknown, "image": engine.ErrNoImage, "running": engine.ErrRunning}

// Err is the problem as the error that it was on the Mac.
func (a Answer) Err() error {
	switch kind := kinds[a.Kind]; {
	case a.Problem == "":
		return nil
	case kind == nil:
		return errors.New(a.Problem)
	case a.Problem == kind.Error():
		return kind
	default:
		return refusal{kind, a.Problem}
	}
}

// A refusal is one of the errors that the engine names, in other words.
type refusal struct {
	kind error
	why  string
}

func (r refusal) Error() string { return r.why }
func (r refusal) Unwrap() error { return r.kind }

// Write sends a request or an answer.
func Write(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// The log of an attempt is a file of frames, and Follow sends it as it is. A frame has a byte that
// says what it is, the length of its text in four bytes, and the text.
const (
	frameEnd    = 0 // nothing comes after it; it is not in the file
	frameOutput = 1
	frameError  = 2

	frameHead = 5
	frameText = 32 << 10 // at most
)

// ReadLog passes on a log that begins at a place in the file. It returns nil when the attempt has
// ended and nothing is missing.
func ReadLog(r io.Reader, at int64, each func(at int64, isError bool, text []byte) error) error {
	in := bufio.NewReaderSize(r, frameHead+frameText)
	var head [frameHead]byte
	for {
		if _, err := io.ReadFull(in, head[:]); err != nil {
			return errors.Join(errors.New("the log broke off"), err)
		}
		if head[0] == frameEnd {
			return nil
		}
		n := binary.BigEndian.Uint32(head[1:])
		if n > frameText || head[0] != frameOutput && head[0] != frameError {
			return errors.New("the log cannot be read")
		}
		text := make([]byte, n)
		if _, err := io.ReadFull(in, text); err != nil {
			return errors.Join(errors.New("the log broke off"), err)
		}
		at += frameHead + int64(n)
		if err := each(at, head[0] == frameError, text); err != nil {
			return err
		}
	}
}
