//go:build arm64

package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gotry-io/tugg/internal/macos"
)

// sandbox is the cage on a Mac: an account that tugg has for itself, and the system's sandbox.
type sandbox struct {
	own      *macos.Account
	confines Confines
	limit    int64 // of memory, when it was last read
	killed   int64
}

var _ cage = (*sandbox)(nil)

// Run runs a step under the account of this process, which has to be one of tugg's own, and returns
// the code to end with. The other end of alive belongs to the process that sees to the attempt.
// Without that one the step has not run to its end, and no record says so.
func Run(c Confines, alive io.Reader, out, errOut io.Writer) int {
	if c.Alone != nil {
		return runInMachine(c, alive, out)
	}
	own, err := macos.Own()
	if err != nil {
		fmt.Fprintln(errOut, "tugg:", err)
		return exitProblem
	}
	go func() { _, _ = io.Copy(io.Discard, alive); os.Exit(exitStopped) }()
	return runIn(&sandbox{own: own, confines: c}, c.Places, out, errOut)
}

func (s *sandbox) account(name string, _ []string) (account, error) {
	if name != "" {
		return account{}, errors.New("on a Mac, a step runs under the account that tugg has there")
	}
	return account{uid: s.own.UID, gid: s.own.GID, home: s.own.Home}, nil
}

func (*sandbox) docker(Places) error { return errors.New("there is none in the sandbox of a Mac") }

func (s *sandbox) start(step Step, command []string, _ account) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	rules, err := s.rules(step, self)
	if err != nil {
		return nil, err
	}
	return append([]string{"/usr/bin/sandbox-exec", "-p", rules, self, "start", ""}, command...), nil
}

// closed are the directories in the home directory that are not the step's.
func (s *sandbox) closed() []string {
	return []string{s.own.Place(), filepath.Join(s.own.Home, ".ssh")}
}

func (s *sandbox) reaches(path string) bool {
	in := func(dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }
	return slices.ContainsFunc(append([]string{s.own.Home}, s.own.Temporary...), in) && !slices.ContainsFunc(s.closed(), in)
}

// rules are in the language of sandbox-exec. Of several that fit, the last one counts. Several
// conditions in one rule mean that one of them is enough.
func (s *sandbox) rules(step Step, self string) (string, error) {
	var b strings.Builder
	var problem error
	quoted := func(paths ...string) []any {
		var all []any
		for _, p := range paths {
			if strings.ContainsAny(p, "\"\\\n") || !filepath.IsAbs(p) {
				problem = fmt.Errorf("the path %q cannot be a part of a rule", p)
			}
			all = append(all, `"`+p+`"`)
		}
		return all
	}
	rule := func(format string, paths ...string) { fmt.Fprintf(&b, format+"\n", quoted(paths...)...) }
	rule(`(version 1)`)
	rule(`(allow default)`)
	rule(`(deny file-write*)`)
	rule(`(allow file-write* (subpath %s) (subpath "/dev"))`, s.own.Home)
	for _, dir := range s.own.Temporary {
		rule(`(allow file-write* (subpath %s))`, dir)
	}
	rule(`(deny file-read* (subpath "/Users") (subpath "/Volumes"))`)
	rule(`(allow file-read* (subpath %s))`, s.own.Home)
	rule(`(allow file-read-metadata (literal "/Users"))`)
	// What package managers have put there differs from Mac to Mac, and nothing declares it.
	rule(`(deny file-read* (subpath "/opt") (subpath "/usr/local"))`)
	rule(`(deny file-read* file-write* (subpath %s) (subpath %s))`, s.closed()...)
	// Without its rights, tugg would not reach its own files there.
	rule(`(deny file-write-mode file-write-flags file-write-acl file-write-owner (literal %s))`, s.own.Home)
	rule(`(allow file-read* (literal %s))`, self)
	if !s.confines.Network {
		rule(`(deny network*)`)
		rule(`(allow network* (local unix-socket))`)
		rule(`(allow network* (remote unix-socket))`)
		rule(`(allow network-bind (local ip "*:*"))`)
		rule(`(allow network-inbound (local ip "localhost:*"))`)
		rule(`(allow network-outbound (remote ip "localhost:*"))`)
		// The system looks up names for programs, and asks other machines.
		rule(`(deny network-outbound (literal "/private/var/run/mDNSResponder"))`)
	}
	rule(`(deny signal)`)
	rule(`(allow signal (target same-sandbox))`)
	for _, program := range step.Outside {
		rule(`(allow process-exec (with no-sandbox) (literal %s))`, program)
	}
	return b.String(), problem
}

func (s *sandbox) end() error { return s.own.EndAll() }

func (*sandbox) free(p Places) (int64, error) {
	free, _, err := OnDisk(p.Attempt)
	return free, err
}

// watch cannot see what a process sends. What is closed is not used.
func (s *sandbox) watch(step Step, first func(Network)) func() Network {
	var seen Network
	switch {
	case s.confines.Network:
		seen.Unwatched = "a Mac does not say what its programs send"
	case len(step.Outside) > 0:
		seen.Unwatched = strings.Join(step.Outside, " and ") + " may run outside the sandbox"
	}
	if seen.Used() {
		first(seen)
	}
	return func() Network { return seen }
}

func (s *sandbox) use() (processor time.Duration, held int64, err error) {
	text, err := os.ReadFile(s.confines.Memory)
	if err == nil {
		s.limit, err = strconv.ParseInt(string(text), 10, 64)
	}
	if err != nil && s.limit == 0 {
		return 0, 0, err
	}
	use, err := s.own.Using()
	if err != nil {
		return 0, 0, err
	}
	if use.Memory > s.limit && s.killed == 0 {
		s.killed = int64(use.Processes) // the runner ends them now
	}
	var ended syscall.Rusage // of the command, and of all that it has waited for
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ended); err != nil {
		return 0, 0, err
	}
	return use.Processor + time.Duration(ended.Utime.Nano()+ended.Stime.Nano()), use.Memory, nil
}

func (s *sandbox) killedForMemory() (int64, bool, error) { return s.killed, true, nil }

// Start turns this process into the step's command, for the account if one is named. It returns only if it
// fails.
func Start(who string, command []string) (code int, err error) {
	if who != "" {
		if err := turnInto(who); err != nil {
			return exitProblem, err
		}
	}
	return become(command)
}
