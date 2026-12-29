//go:build arm64

package runner

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/gotry-io/tugg/internal/macos"
)

// ownMachine is the cage of a step that may change macOS: a virtual machine that is deleted after it. The
// runner is an administrator there with all rights, and so is the command if it wants. Nothing has to be kept
// from the step, but the runner still ends and measures it.
type ownMachine struct {
	whole  *macos.Whole
	c      Confines
	out    framed
	outer  atomic.Int64 // what is free on the disk of the Mac
	killed int64
}

var _ cage = (*ownMachine)(nil)

const (
	most     = 1 << 20         // of a line from the Mac
	tooWrong = 2 * time.Second // for the clock of the machine, which stands still while its Mac sleeps
)

// runInMachine is Run in a machine of the step's own. It writes frames, so that the Mac gets everything
// through one connection.
func runInMachine(c Confines, mac io.Reader, to io.Writer) int {
	var mu sync.Mutex
	out, errOut := framed{&mu, to, FrameOutput}, framed{&mu, to, FrameError}
	defer func() { _, _ = to.Write(Frame(FrameEnd, nil)) }()
	refuse := func(err error) int {
		fmt.Fprintln(errOut, "tugg:", err)
		return exitProblem
	}
	whole, err := macos.InMachine()
	if err != nil {
		return refuse(err)
	}
	// Over SSH it would be 256. A program that asks for a limit keeps it for what it starts.
	if err := openMost(); err != nil {
		return refuse(fmt.Errorf("allowing many open files: %w", err))
	}
	os.Clearenv()
	for _, one := range c.Alone.Env {
		if name, value, ok := cutVariable(one); ok {
			os.Setenv(name, value)
		}
	}
	m := &ownMachine{whole: whole, c: c, out: framed{&mu, to, FrameUse}}
	m.outer.Store(c.Alone.Free)
	go m.listen(mac)
	return runIn(m, c.Places, out, errOut)
}

func cutVariable(one string) (name, value string, ok bool) {
	for i := range len(one) {
		if one[i] == '=' {
			return one[:i], one[i+1:], i > 0
		}
	}
	return "", "", false
}

func openMost() error {
	var now syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &now); err != nil {
		return err
	}
	each, err := syscall.SysctlUint32("kern.maxfilesperproc")
	if err != nil {
		return err
	}
	now.Cur = min(now.Max, uint64(each))
	return syscall.Setrlimit(syscall.RLIMIT_NOFILE, &now)
}

// listen hears what the Mac says. When nobody is there any more, nobody records how the step ends.
func (m *ownMachine) listen(mac io.Reader) {
	for lines := bufio.NewReaderSize(mac, most); ; {
		line, err := lines.ReadSlice('\n')
		var w Word
		if err != nil || json.Unmarshal(line, &w) != nil {
			os.Exit(exitStopped)
		}
		m.outer.Store(w.Free)
		if off := time.Until(time.Unix(0, w.Time)); off.Abs() > tooWrong {
			t := syscall.NsecToTimeval(w.Time)
			_ = syscall.Settimeofday(&t)
		}
	}
}

func (m *ownMachine) account(name string, _ []string) (account, error) {
	if name != "" {
		return account{}, errors.New("in a machine with macOS, a step runs under the account that tugg has made there")
	}
	who, err := user.Lookup(m.c.Alone.User)
	if err != nil {
		return account{}, err
	}
	uid, okUser := number(who.Uid)
	gid, okGroup := number(who.Gid)
	if !okUser || !okGroup {
		return account{}, fmt.Errorf("the account %s has no valid numbers", who.Username)
	}
	return account{uid: uid, gid: gid, home: who.HomeDir}, nil
}

func (*ownMachine) docker(Places) error {
	return errors.New("there is none in a machine with macOS")
}

func (*ownMachine) start(_ Step, command []string, who account) ([]string, error) {
	self, err := os.Executable()
	return append([]string{self, "start", who.String()}, command...), err
}

// turnInto gives this process to an account. The system looks up its groups when they matter.
func turnInto(who string) error {
	a, err := parseAccount(who)
	if err != nil {
		return err
	}
	groups := []uint32{uint32(a.gid)}
	const initgroups = 243
	if _, _, errno := syscall.RawSyscall(initgroups, 1, uintptr(unsafe.Pointer(&groups[0])), uintptr(a.uid)); errno != 0 {
		return fmt.Errorf("setting the groups: %w", errno)
	}
	if err := syscall.Setgid(a.gid); err != nil {
		return fmt.Errorf("setting the group: %w", err)
	}
	if err := syscall.Setuid(a.uid); err != nil {
		return fmt.Errorf("setting the user: %w", err)
	}
	return nil
}

// reaches is true, because nothing in the machine is not the step's.
func (*ownMachine) reaches(string) bool { return true }

func (m *ownMachine) end() error { return m.whole.EndAll() }

// free is what is left on the Mac, where the disk of the machine grows. The machine sees only its own.
func (m *ownMachine) free(p Places) (int64, error) {
	inside, _, err := OnDisk(p.Attempt)
	return min(inside, m.outer.Load()), err
}

// watch cannot tell a step from macOS, which talks to the network all the time.
func (m *ownMachine) watch(_ Step, first func(Network)) func() Network {
	seen := NetworkAlone(m.c.Network)
	if seen.Used() {
		first(seen)
	}
	return func() Network { return seen }
}

func (m *ownMachine) use() (processor time.Duration, held int64, err error) {
	use, err := m.whole.Using()
	if err != nil {
		return 0, 0, err
	}
	if use.Memory > m.c.Alone.Memory && m.killed == 0 {
		m.killed = int64(use.Processes) // the runner ends them now
	}
	var ended syscall.Rusage // of the command, and of all that it has waited for
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ended); err != nil {
		return 0, 0, err
	}
	processor = use.Processor + time.Duration(ended.Utime.Nano()+ended.Stime.Nano())
	now, err := json.Marshal(Now{Memory: use.Memory, Processor: int64(processor)})
	if err != nil {
		return 0, 0, err
	}
	_, err = m.out.Write(now)
	return processor, use.Memory, err
}

func (m *ownMachine) killedForMemory() (int64, bool, error) { return m.killed, true, nil }
