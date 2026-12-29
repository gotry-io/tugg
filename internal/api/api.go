// Package api has the requests and answers between the command line and the coordinator:
// HTTP and JSON on a Unix socket.
package api

import (
	"time"

	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/runner"
)

// The paths. Files are sent and fetched by checksum.
const (
	PathMissing = "/v1/files/missing" // POST Contents, answered with the Contents that are not there
	PathFiles   = "/v1/files"         // POST: for each file a line with its Content, then its bytes; GET with ?sum=
	PathTasks   = "/v1/tasks"         // POST a Request, answered with a Task; GET the latest Tasks
	PathWorkers = "/v1/workers"       // GET, with ?now=1 for what is used at this moment; POST a NewWorker, answered with a Worker; DELETE with ?name=, and &lost=1 if it will not answer again
	PathConfig  = "/v1/config"        // GET a Config
	// PathTasks/{id}: GET a Task. PathTasks/{id}/events: GET Events, one per line, until the
	// task has ended. PathTasks/{id}/cancel: POST.
)

// Content names a file's bytes.
type Content struct {
	Sum  string `json:"sum"`
	Size int64  `json:"size"`
}

// A Request asks for a command to be run.
type Request struct {
	Key         string      `json:"key"`     // the same one, when a request is sent again
	Project     string      `json:"project"` // tells projects apart
	Name        string      `json:"name"`    // the project's, for people
	Command     string      `json:"command"` // as typed
	Environment Environment `json:"environment"`
	Step        runner.Step `json:"step"`
	Settings    Settings    `json:"settings"`
	Refresh     bool        `json:"refresh,omitempty"` // look up what the image's tag stands for
}

// An Environment is an image and what is installed on it.
type Environment struct {
	Name    string    `json:"name,omitempty"`   // that the project gives to it, if it has more than one
	System  string    `json:"system,omitempty"` // engine.MacOS or engine.MacOSMachine, or empty for a container
	Image   string    `json:"image"`
	Install []Install `json:"install,omitempty"`
	Shared  []string  `json:"shared,omitempty"` // those of the step's caches that all projects have in common
}

// Install is a command and the files it needs.
type Install struct {
	Run   string        `json:"run"`
	Files []runner.File `json:"files,omitempty"`
}

// The limits of a step for which the project sets none (docs/design/assignment.md).
const (
	UsualTime     = time.Hour
	UsualLog      = 64 << 20
	UsualKeepFree = 5 << 30
)

// Settings are the project's limits for a command. Zero stands for the usual one.
type Settings struct {
	Memory     int64    `json:"memory,omitempty"`
	CPUs       int      `json:"cpus,omitempty"`
	Offline    bool     `json:"offline,omitempty"`
	Repeatable bool     `json:"repeatable,omitempty"`
	On         []string `json:"on,omitempty"` // labels that the worker has to have, all of them
}

// A State says where a task is.
type State string

// The states. The last five are endings (docs/design/attempts.md).
const (
	Waiting     State = "waiting"
	Running     State = "running"
	Succeeded   State = "succeeded"
	Failed      State = "failed"
	Canceled    State = "canceled"
	Interrupted State = "interrupted"
	Unable      State = "unable" // tugg could not run it, which says nothing about the command
)

// Ended says whether a state is an ending.
func (s State) Ended() bool { return s != Waiting && s != Running }

// A Task is one command of a project.
type Task struct {
	ID      int64         `json:"id"`
	Project string        `json:"project"`
	Command string        `json:"command"`
	In      string        `json:"in,omitempty"` // the name of its environment, if it has one
	State   State         `json:"state"`
	Exit    int           `json:"exit"`              // the command's, if it ended by itself
	Reason  string        `json:"reason,omitempty"`  // of a state other than succeeded
	Worker  string        `json:"worker,omitempty"`  // where it ran last
	Waits   string        `json:"waits,omitempty"`   // for what, at this moment
	Outputs []runner.File `json:"outputs,omitempty"` // to bring back
	Created time.Time     `json:"created"`
	Started time.Time     `json:"started,omitzero"`
	Ended   time.Time     `json:"ended,omitzero"`
}

// Title is what people see of a command: the command, and the name of its environment if it has one.
func Title(command, in string) string {
	if in == "" {
		return command
	}
	return command + " (" + in + ")"
}

// An Event is a part of what a person sees of a task.
type Event struct {
	Kind EventKind `json:"kind"`
	Text []byte    `json:"text,omitempty"`
	Task *Task     `json:"task,omitempty"` // with EventEnd
}

// An EventKind says what an event is.
type EventKind string

// The kinds of events.
const (
	EventNote   EventKind = "note" // something tugg says
	EventOutput EventKind = "out"
	EventError  EventKind = "err"
	EventEnd    EventKind = "end"
)

// A Worker is a machine that runs steps.
type Worker struct {
	Name          string    `json:"name"`
	Address       string    `json:"address"`          // for ssh, or Local
	Labels        []string  `json:"labels,omitempty"` // that its owner has given to it
	Architecture  string    `json:"architecture,omitempty"`
	Speed         float64   `json:"speed,omitempty"`      // of one processor, compared with others
	Processors    int       `json:"processors,omitempty"` // that tugg may use
	Memory        int64     `json:"memory,omitempty"`     // that tugg may use
	HasProcessors int       `json:"has_processors,omitempty"`
	HasMemory     int64     `json:"has_memory,omitempty"`
	Kept          int64     `json:"kept,omitempty"`     // on its disk, when that was last weighed
	MayKeep       int64     `json:"may_keep,omitempty"` // that tugg may
	Steps         []Step    `json:"steps"`              // that run there, the oldest first
	Load          load.Load `json:"load,omitzero"`      // of the machine, whoever uses it
	AwaySince     time.Time `json:"away_since,omitzero"`
	Problem       string    `json:"problem,omitempty"`

	NoContainers bool     `json:"no_containers,omitempty"` // it is a Mac that only runs steps on itself
	Images       []string `json:"images,omitempty"`        // macOS and each Xcode, if it runs steps on itself
	Accounts     []string `json:"accounts,omitempty"`      // under which it does, as ssh reaches them
	Virtual      bool     `json:"virtual,omitempty"`       // it starts virtual machines for steps that start containers
	Macs         []string `json:"macs,omitempty"`          // macOS and each Xcode in its machines for steps that change macOS, if it has some
	Note         string   `json:"note,omitempty"`          // for its owner, about these machines
}

// A NewWorker is a machine that is to become a worker, or is to be looked at anew.
type NewWorker struct {
	Name     string   `json:"name"`
	Address  string   `json:"address"`
	Accounts []string `json:"accounts,omitempty"` // for steps on macOS. Without any, a worker keeps those that it has
	Macs     bool     `json:"macs,omitempty"`     // machines with macOS have been prepared there. A worker keeps them
}

// Config is what the coordinator says about the owner's file, and about its own computer.
type Config struct {
	Problem string `json:"problem,omitempty"` // for people
	Kept    int64  `json:"kept,omitempty"`    // on the disk there: files, outputs, logs and records
	MayKeep int64  `json:"may_keep,omitempty"`
}

// A Step is a part of a task that runs on a worker.
type Step struct {
	Task       int64     `json:"task"`
	Project    string    `json:"project"`
	Command    string    `json:"command"` // the task's
	In         string    `json:"in,omitempty"`
	Doing      string    `json:"doing"` // which part of it
	Since      time.Time `json:"since"`
	Processors int       `json:"processors"` // set aside for it
	Memory     int64     `json:"memory"`     // set aside for it
	Now        *Use      `json:"now,omitempty"`
}

// Use is what a step uses at one moment.
type Use struct {
	Processors float64 `json:"processors"`
	Memory     int64   `json:"memory"`
}

// Local is the address of the coordinator's own machine as a worker.
const Local = "local"

// A Failure is the answer to a request that did not succeed.
type Failure struct {
	Error string `json:"error"`
	Asks  bool   `json:"asks,omitempty"` // whether it is an Asks
}

// An Asks is an error of ssh that is over when a person has answered what ssh asks.
type Asks struct{ Reason error }

func (a Asks) Error() string { return a.Reason.Error() }
