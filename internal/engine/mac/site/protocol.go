// Package site is what the ways to run steps on macOS have in common on the Mac itself: the operations of the
// engine, which are asked for over SSH, and the files of attempts, volumes and environments. The engine starts
// the program anew for each operation. An attempt goes on in a process of its own, without a connection
// (docs/design/macos.md, docs/design/macos-machines.md).
//
// Each operation begins with a line of JSON, the request, and is answered with another. What
// follows depends on the operation.
package site

import (
	"encoding/json"
	"errors"
	"io"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/runner"
)

// Word is the first argument of the program, before the name of the installation and the operation.
const Word = "mac"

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
	Weigh       = "weigh"
	Remove      = "remove"
	Look        = "look"      // what Prepare would do. These two are only for machines
	Prepare     = "prepare"   // after the answer comes News until it is done
	supervise   = "supervise" // in the background, by Begin
)

// Machines is added to the name of an installation for the directory of those of its steps that have a machine of
// their own.
const Machines = "-macos"

// Helper comes before the checksum of the program in the name that it has on the Mac.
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
	Machine *engine.Machine `json:"machine,omitempty"`
	Image   *engine.Image   `json:"image,omitempty"`
	Use     *engine.Use     `json:"use,omitempty"`
	Items   []engine.Item   `json:"items,omitempty"`

	Preparation *Preparation `json:"preparation,omitempty"`
}

// A Preparation is how far a Mac is from giving steps a machine with macOS, and what it takes.
type Preparation struct {
	Has    string `json:"has,omitempty"`   // the version that is there
	Lacks  string `json:"lacks,omitempty"` // why the system that was made smaller is not there
	Newest string `json:"newest"`          // the version that Apple offers for this Mac
	Fetch  int64  `json:"fetch"`           // bytes that still have to come from Apple
	Free   int64  `json:"free"`            // bytes on the disk
	Needs  int64  `json:"needs"`           // bytes on the disk while it is made
}

// News say how a preparation goes on. The last ones say how it has ended.
type News struct {
	Text    string `json:"text,omitempty"`
	Passing bool   `json:"passing,omitempty"` // the next news take their place
	Problem string `json:"problem,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

var kinds = map[string]error{
	"unknown": engine.ErrUnknown, "image": engine.ErrNoImage, "running": engine.ErrRunning, "full": engine.ErrFull,
}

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
		return Refusal{kind, a.Problem}
	}
}

// A Refusal is one of the errors that the engine names, in other words.
type Refusal struct {
	Kind error
	Why  string
}

func (r Refusal) Error() string { return r.Why }
func (r Refusal) Unwrap() error { return r.Kind }

func failed(err error) Answer {
	a := Answer{Problem: err.Error()}
	for kind, one := range kinds {
		if errors.Is(err, one) {
			a.Kind = kind
		}
	}
	return a
}

// Write sends a request or an answer.
func Write(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// Refuse answers with a problem, whatever was asked for.
func Refuse(out io.Writer, err error) error { return Write(out, failed(err)) }

// ReadLog passes on a log that begins at a place in its file. The log of an attempt is a file of frames, and
// Follow sends it as it is. ReadLog returns nil when the attempt has ended and nothing is missing.
func ReadLog(r io.Reader, at int64, each func(at int64, isError bool, text []byte) error) error {
	return runner.ReadFrames(r, func(kind byte, text []byte) error {
		at += runner.FrameHead + int64(len(text))
		return each(at, kind == runner.FrameError, text)
	})
}
