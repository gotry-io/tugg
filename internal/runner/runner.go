// Package runner is the program that tugg puts into containers, and the other end of what is
// said to it (docs/design/runner.md). It receives a step's files, starts its command and
// writes down how the command ended.
package runner

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/pattern"
)

// Places are the directories the runner works in.
type Places struct {
	Work    string `json:"work"`    // where the step's files are, and where its command starts
	Store   string `json:"store"`   // the project's files by checksum; a step can only read it
	Attempt string `json:"attempt"` // the step, how it ended and what it left
}

// Inside are the places in a container.
var Inside = Places{Work: "/work", Store: "/.tugg/store", Attempt: "/.tugg/attempt"}

// InImage is where the image that carries the runner to a worker has it.
const InImage = "/tugg-runner"

// Machine is where a step that starts containers finds the files of its virtual machine. They have the
// programs of Docker, and the runner starts another one with them, for this step alone
// (docs/design/virtual-machines.md).
const Machine = "/.tugg/machine"

// A File belongs to a step, or was left by one.
type File struct {
	Path string `json:"path"` // below Work, with slashes
	Sum  string `json:"sum,omitempty"`
	Size int64  `json:"size,omitempty"`
	Exec bool   `json:"exec,omitempty"`
	Link string `json:"link,omitempty"` // for a symbolic link, where it points; it has no contents
}

// A Step is what the runner needs to know to run one.
type Step struct {
	Command []string `json:"command"`
	Env     []string `json:"env,omitempty"`    // in addition to the image's
	User    string   `json:"user,omitempty"`   // the image's user, as the image names it
	Dir     string   `json:"dir,omitempty"`    // where the command starts, below Work
	Caches  []string `json:"caches,omitempty"` // directories that are volumes, and belong to the user
	Files   []File   `json:"files,omitempty"`
	Outputs []string `json:"outputs,omitempty"` // patterns
	Git     bool     `json:"git,omitempty"`     // put the files in a new Git index, if there is Git
	Outside []string `json:"outside,omitempty"` // programs that run without the sandbox of a Mac, by their paths

	// Containers says that the command starts containers, with a Docker that only this step has. That takes a
	// container with all rights over its machine.
	Containers bool `json:"containers,omitempty"`

	TimeLimit time.Duration `json:"time_limit"`
	LogLimit  int64         `json:"log_limit"` // bytes
	KeepFree  int64         `json:"keep_free"` // bytes of the worker's disk
}

// Validate finds what would make a step mean something else than was written.
func (s *Step) Validate() error {
	if len(s.Command) == 0 || s.Command[0] == "" {
		return errors.New("there is no command")
	}
	if s.TimeLimit <= 0 || s.LogLimit <= 0 || s.KeepFree < 0 {
		return errors.New("a limit is missing")
	}
	seen := map[string]bool{}
	for _, f := range s.Files {
		if !filepath.IsLocal(f.Path) || path.Clean(f.Path) != f.Path || f.Path == "." || strings.ContainsRune(f.Path, 0) {
			return fmt.Errorf("not the path of a file in the project: %q", f.Path)
		}
		if seen[f.Path] {
			return fmt.Errorf("%s is in the list twice", f.Path)
		}
		seen[f.Path] = true
		if f.Link == "" && (!checksum.MatchString(f.Sum) || f.Size < 0) {
			return fmt.Errorf("%s has no valid checksum or size", f.Path)
		}
	}
	if s.Dir != "" && !filepath.IsLocal(s.Dir) {
		return fmt.Errorf("not a directory in the project: %q", s.Dir)
	}
	for _, o := range s.Outside {
		if !path.IsAbs(o) || path.Clean(o) != o || strings.ContainsAny(o, "\"\\\n\x00") {
			return fmt.Errorf("not the full path of a program: %q", o)
		}
	}
	for _, o := range s.Outputs {
		if !pattern.Valid(o) {
			return fmt.Errorf("not a pattern for files in the project: %q", o)
		}
	}
	return nil
}

// An Ending is written when the command has ended or could not be started, and only then.
type Ending struct {
	Exit    int      `json:"exit"`              // the command's code; 128 and the signal's number if one ended it
	Problem string   `json:"problem,omitempty"` // why the runner could not start the command, or not keep its outputs
	Limit   Limit    `json:"limit,omitempty"`   // the limit because of which the runner ended it
	Memory  int64    `json:"killed_for_memory,omitempty"`
	Unsure  bool     `json:"memory_unwatched,omitempty"` // the kernel does not tell what the memory limit ended; the engine has to
	Missing []string `json:"missing,omitempty"`          // outputs that are not there
	Damaged []string `json:"damaged,omitempty"`          // checksums whose contents in the store are wrong; the command was not started
	Outputs []File   `json:"outputs,omitempty"`
	Network Network  `json:"network"`
	Usage   Usage    `json:"usage"`
}

// Succeeded says whether the step did what it was to do.
func (e *Ending) Succeeded() bool { return e.well() && !e.Unsure }

// well leaves out what the runner cannot know on every kernel.
func (e *Ending) well() bool {
	return e.Exit == 0 && e.Problem == "" && e.Limit == "" && e.Memory == 0 && len(e.Missing) == 0 && len(e.Damaged) == 0
}

// Settle adds what the engine knows to an ending of which the runner was not sure.
func (e *Ending) Settle(outOfMemory bool) {
	e.Unsure = false
	if outOfMemory {
		e.Memory = 1
	}
}

// A Limit is one the runner enforces.
type Limit string

// The limits.
const (
	Time Limit = "time"
	Disk Limit = "disk"
)

// Network says whether anything left the container.
type Network struct {
	Unwatched string   `json:"unwatched,omitempty"` // why the runner could not watch
	Packets   int64    `json:"packets,omitempty"`
	First     string   `json:"first,omitempty"` // where the first one went
	Names     []string `json:"names,omitempty"` // looked up
}

// Used says whether the step used the network, or may have.
func (n Network) Used() bool { return n.Unwatched != "" || n.Packets > 0 }

// Usage is what the step took.
type Usage struct {
	Duration  time.Duration `json:"duration"`
	Processor time.Duration `json:"processor"`
	Held      int64         `json:"held"` // the most bytes, as seen twice a second; without the files that the kernel kept in memory
}

func (p Places) blob(sum string) string { return filepath.Join(p.Store, sum[:2], sum) }

func (p Places) step() string    { return filepath.Join(p.Attempt, "step.json") }
func (p Places) started() string { return filepath.Join(p.Attempt, "started") }
func (p Places) network() string { return filepath.Join(p.Attempt, "network.json") }
func (p Places) ending() string  { return filepath.Join(p.Attempt, "ending.json") }
func (p Places) outputs() string { return filepath.Join(p.Attempt, "outputs") }
