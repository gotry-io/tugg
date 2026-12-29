// Package engine is the boundary to what runs steps on a worker (docs/design/engines.md).
// Its operations are what tugg needs, whatever the engine is. What an engine calls things,
// its codes and the texts of its errors stay inside its own package.
package engine

import (
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
)

// An Engine runs attempts on one worker. Every implementation passes the tests in enginetest.
type Engine interface {
	// Describe says what the worker offers to containers.
	Describe(ctx context.Context) (Machine, error)

	// Resolve makes sure that the worker has an image, and names it by checksum. A name that
	// has a checksum already keeps it.
	Resolve(ctx context.Context, image string) (Image, error)

	// Import makes an environment that holds one executable and nothing else.
	Import(ctx context.Context, environment, path string, program []byte) error

	// Talk runs a short command and connects to its input and output. Reading ends with
	// io.EOF when it succeeded, and with an error that has its error output when not.
	Talk(ctx context.Context, talk Talk) (io.ReadWriteCloser, error)

	// Begin starts an attempt, which goes on without a connection. An attempt that was begun
	// before is not started again, and that is not an error. ErrUnknown says that there is no
	// such environment, and not whether the attempt was begun before.
	Begin(ctx context.Context, attempt Attempt) error

	// Follow passes on the log of an attempt from a position, "" for the beginning. It returns
	// nil when the attempt has ended and all of its log has been passed on, and ErrUnknown for
	// one that was never started.
	Follow(ctx context.Context, attempt string, from Position, each func(Entry) error) error

	// OutOfMemory says whether the memory limit has ended a process of an ended attempt. It is
	// asked when the kernel does not tell the runner.
	OutOfMemory(ctx context.Context, attempt string) (bool, error)

	// Measure says what an attempt uses at this moment.
	Measure(ctx context.Context, attempt string) (Use, error)

	// Limit gives a running attempt another limit of memory, larger or smaller. One that has ended
	// stays as it is.
	Limit(ctx context.Context, attempt string, memory Memory) error

	// Keep makes an environment of an ended attempt. It does not contain volumes.
	Keep(ctx context.Context, attempt, environment string) error

	// End ends an attempt by force. One that has ended stays as it is.
	End(ctx context.Context, attempt string) error

	// List names everything tugg has placed on the worker.
	List(ctx context.Context) ([]Item, error)

	// Weigh lists the environments, images and volumes among these with their sizes, or Unweighed volumes. An image
	// that is a part of the machine is not there, since nobody could fetch it again.
	Weigh(ctx context.Context) ([]Item, error)

	// Remove deletes one of these, also when it is running. If it does not exist, that is
	// not an error. An environment can go before those that were made from it.
	Remove(ctx context.Context, item Item) error

	// Close ends the connection, and nothing on the worker.
	Close() error
}

// ErrUnknown is returned for an attempt or an environment that the worker does not have.
var ErrUnknown = errors.New("the worker does not have it")

// ErrNoImage is returned when the registry says that there is no such image, or that it does not
// give it to this user. Any other failure to get one can be over in a moment.
var ErrNoImage = errors.New("the registry does not have it, or asks for a login")

// ErrRunning is returned for what is possible only when an attempt has ended.
var ErrRunning = errors.New("the attempt has not ended")

// ErrFull is returned when the worker cannot start another attempt beside those that run, whoever's they are.
// It can when one has ended, or a moment later.
var ErrFull = errors.New("the worker can run no more at the moment")

// Use is what an attempt uses at one moment.
type Use struct {
	Memory    int64         // without the files that the kernel keeps there and can give up at once
	Processor time.Duration // so far, by those of its processes that run
}

// Memory is how much an attempt can use. When it needs more, one of its processes is ended.
type Memory struct {
	Limit int64 `json:"limit"` // bytes
	Swap  int64 `json:"swap"`  // bytes on top of it, compressed or on the disk. An engine that cannot count them leaves them out

	// Hidden says that the attempt does not see the limit it begins with, but only what the machine has. Programs
	// that choose their size once, by the limit they find, would keep to one that changes later.
	Hidden bool `json:"hidden,omitempty"`
}

// A Machine is what a worker offers to containers. On a Mac that is less than the computer has.
type Machine struct {
	ID           string // of the engine, and never that of another one
	Architecture string // as Go names it
	Processors   int
	Memory       int64
	Images       []string // that are a part of the machine; only a Mac has some
	Note         string   // for its owner, if there is something to do
}

// An Image is one from a registry that a worker has.
type Image struct {
	Name string // with its checksum
	User string // that its commands run as, as the image writes it
}

// The systems that steps ask for.
const (
	Linux = "linux"
	MacOS = "macos"
	// MacOSMachine is macOS in a machine that a step has for itself and may change.
	MacOSMachine = "macos-machine"
)

// A machine with macOS has MacOSMemory more than its step can use, and macOS does not start with less than
// LeastMacOSMemory in all.
const (
	MacOSMemory      = 1 << 30
	LeastMacOSMemory = 4 << 30
)

// Protected is the part of an image's name that stands for macOS as Apple installs it, with System Integrity
// Protection. Only a step that may change macOS can ask for it, and the others have it anyway.
const Protected = "sip"

// AnyXcode asks for an Xcode of whatever version. A machine names its newest one first.
const AnyXcode = "xcode"

// Offers says whether a machine has what a name asks for. Machines name their images with the
// numbers of all builds, such as "macos:27.3.1-26C91,xcode:27.2-27B52". A step asks for "macos", or
// for "xcode:27.2", for AnyXcode, or for one that a machine has named. It can ask for several parts, as in "macos,sip".
func Offers(images []string, name string) bool {
	return slices.ContainsFunc(images, func(image string) bool {
		if image == name {
			return true
		}
		has := strings.Split(image, ",")
		for part := range strings.SplitSeq(name, ",") {
			version, xcode := strings.CutPrefix(part, "xcode:")
			if part != MacOS && !slices.ContainsFunc(has, func(one string) bool {
				return part == Protected && one == part || part == AnyXcode && strings.HasPrefix(one, "xcode:") ||
					xcode && version != "" && strings.HasPrefix(one, part+"-")
			}) {
				return false
			}
		}
		return true
	})
}

// Versions are those of macOS and of each Xcode that a machine names among its images.
func Versions(images []string) (system string, xcodes []string) {
	number := func(part, name string) string {
		text, _ := strings.CutPrefix(part, name+":")
		version, _, _ := strings.Cut(text, "-")
		return version
	}
	for _, image := range images {
		macos, tools, _ := strings.Cut(image, ",")
		system = number(macos, MacOS)
		tools, _, _ = strings.Cut(tools, ",")
		if xcode := number(tools, "xcode"); strings.HasPrefix(tools, "xcode:") && !slices.Contains(xcodes, xcode) {
			xcodes = append(xcodes, xcode)
		}
	}
	return system, xcodes
}

// A Login is what a registry asks for: a name and a password, or a token.
type Login struct{ User, Password, Token string }

// A Source is what an attempt starts from: an image from a registry, or an environment.
type Source struct {
	Image       string // as Resolve names it
	Environment string
}

// A Mount shows a volume to a container. Volumes exist from their first use.
type Mount struct {
	Volume   string
	Path     string
	ReadOnly bool
}

// A Talk is a short command.
type Talk struct {
	Environment string
	Command     []string
	Mounts      []Mount
}

// An Attempt is one run of a step. Its command starts as root, without a shell.
type Attempt struct {
	ID         string
	From       Source
	Command    []string
	Mounts     []Mount
	Memory     Memory
	Processors []int // which of the machine's, counted from 0
	Processes  int64 // at most
	Network    bool

	// Machine is where the attempt finds the files of its machine, which it can read. It then has all
	// rights over the machine, so that it can run containers itself. An engine does that only in a
	// machine that has nothing but what is tugg's.
	Machine string
}

// An Entry is a part of a log.
type Entry struct {
	Error bool // whether it was written to the error output
	Text  []byte
	After Position // where the log goes on after this
}

// A Position is a place in the log of an attempt. Only the engine that gave it can read it.
type Position string

// A Kind says what an item is.
type Kind string

// The kinds.
const (
	KindAttempt     Kind = "attempt"
	KindTalk        Kind = "talk"
	KindEnvironment Kind = "environment"
	KindImage       Kind = "image" // from a registry, and tugg had it fetched
	KindVolume      Kind = "volume"
)

// An Item is something tugg has placed on a worker.
type Item struct {
	Kind    Kind
	ID      string
	Running bool // for an attempt or a talk
	Useless bool // for an environment: it takes up space, and nothing can begin from it

	// Size is what it takes on the disk, without what it shares with the one that it was made from. Only Weigh
	// says it.
	Size int64
}

// Unweighed is the size of a volume that an engine could only find out together with those of others, which can be
// large. The runner adds up its files instead.
const Unweighed = -1

// ImageID is the ID of the item for an image, by the name that Resolve has given to it.
func ImageID(name string) string {
	_, checksum, _ := strings.Cut(name, "@sha256:")
	return checksum
}

var identifier = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,98}[a-z0-9])?$`)

// ValidID says whether a text can name an attempt, an environment, a volume or an installation
// of tugg: small letters, digits and hyphens between them, up to 100.
func ValidID(id string) bool { return identifier.MatchString(id) }
