//go:build darwin && arm64

package macos

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// What the system's library does for proc_pidpath and its like, which are not calls of the kernel
// themselves (sys/proc_info.h).
const (
	procInfo          = 336 // the call
	pidInfo           = 2   // what is asked
	pidUsage          = 9
	flavorPath        = 11 // what is asked about
	flavorCoalition   = 20
	usageVersion      = 2
	longestPath       = 4096
	coalitionsLength  = 40
	endingTime        = 10 * time.Second
	pauseBetweenKills = 5 * time.Millisecond
)

// A Group is what the kernel calls a coalition: a job of launchd, and everything that descends from
// it. A process cannot leave it, also not by leaving its parent.
type Group uint64

// A process is one of the account's.
type process struct {
	pid, parent int
	started     syscall.Timeval
	ruid        uint32
	path        string
	group       Group
}

// ofSystem is where macOS has its services. Nobody can write there.
var ofSystem = []string{"/System/", "/usr/libexec/", "/usr/sbin/"}

func ask(what, pid, flavor int, buffer unsafe.Pointer, size int) error {
	_, _, errno := unix.Syscall6(procInfo, uintptr(what), uintptr(pid), uintptr(flavor), 0, uintptr(buffer), uintptr(size))
	if errno != 0 {
		return errno
	}
	return nil
}

func pathOf(pid int) string {
	b := make([]byte, longestPath)
	if ask(pidInfo, pid, flavorPath, unsafe.Pointer(&b[0]), len(b)) != nil {
		return "" // it has ended, or it is another account's
	}
	if end := bytes.IndexByte(b, 0); end >= 0 {
		b = b[:end]
	}
	return string(b)
}

func groupOf(pid int) (Group, error) {
	var b [coalitionsLength / 8]uint64
	err := ask(pidInfo, pid, flavorCoalition, unsafe.Pointer(&b[0]), coalitionsLength)
	return Group(b[0]), err
}

// OwnGroup is the group of this process, and of everything that it starts.
func OwnGroup() (Group, error) { return groupOf(os.Getpid()) }

// all lists the processes of the system by number, with what is known of all of them.
func all() (map[int]process, error) {
	list, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("listing the processes: %w", err)
	}
	found := make(map[int]process, len(list))
	for _, p := range list {
		const zombie = 5
		if p.Proc.P_stat == zombie {
			continue
		}
		pid := int(p.Proc.P_pid)
		found[pid] = process{
			pid: pid, parent: int(p.Eproc.Ppid), ruid: p.Eproc.Pcred.P_ruid,
			started: syscall.Timeval{Sec: p.Proc.P_starttime.Sec, Usec: p.Proc.P_starttime.Usec},
		}
	}
	return found, nil
}

// running lists the account's processes: those of steps, and services that launchd has started for
// them, such as the one for simulators. It leaves out
//   - tugg's own, which run what is in Place, but for the runner of another step. Nobody else ends
//     that one if it is still there;
//   - the sessions of SSH with what they have started. A session descends from a process of root's,
//     and what a step leaves behind does not;
//   - the services of macOS itself. They keep nothing of a step but what is in its files, and
//     launchd lets whoever needs one wait for ten seconds if it was ended shortly before.
func (a *Account) running(groups []Group) (step, services []process, err error) {
	every, err := all()
	if err != nil {
		return nil, nil, err
	}
	me := os.Getpid()
	session := func(p process) bool {
		for p.parent > 1 && p.pid != me {
			above, ok := every[p.parent]
			if !ok {
				return false // it has just ended, and what it had started belongs to nobody
			}
			p = above
		}
		return p.pid != me && p.ruid != uint32(a.UID)
	}
	for _, p := range every {
		if p.ruid != uint32(a.UID) || p.pid == me || session(p) {
			continue
		}
		p.path = pathOf(p.pid)
		if a.isTuggs(p.path) {
			continue
		}
		p.group, _ = groupOf(p.pid) // if it ended just now, the next look does not find it
		switch ofLaunchd := p.parent == 1 && !slices.Contains(groups, p.group); {
		case ofLaunchd && slices.ContainsFunc(ofSystem, func(dir string) bool { return strings.HasPrefix(p.path, dir) }):
		case ofLaunchd:
			services = append(services, p)
		default:
			step = append(step, p)
		}
	}
	return step, services, nil
}

func (a *Account) isTuggs(program string) bool {
	below, ok := strings.CutPrefix(program, a.Place()+"/")
	_, below, _ = strings.Cut(below, "/")
	return ok && !strings.HasPrefix(below, Volumes+"/")
}

// EndAll ends every process that running lists, and returns when none is left. The groups are those
// of the steps that can have left some. A service that somebody asks for again is a new one.
func (a *Account) EndAll(groups ...Group) error {
	own, err := OwnGroup()
	if err != nil {
		return err
	}
	groups = append(groups, own)
	killed := map[int]syscall.Timeval{}
	for began := time.Now(); ; time.Sleep(pauseBetweenKills) {
		step, services, err := a.running(groups)
		if err != nil {
			return err
		}
		first := len(killed) == 0
		waiting := step
		for _, p := range services {
			if first {
				step = append(step, p)
			} else if killed[p.pid] == p.started {
				waiting = append(waiting, p)
			}
		}
		if len(step) == 0 && len(waiting) == 0 {
			return nil
		}
		if time.Since(began) > endingTime {
			return fmt.Errorf("the process %d (%s) does not end", waiting[0].pid, waiting[0].path)
		}
		for _, p := range step {
			killed[p.pid] = p.started
			_ = syscall.Kill(p.pid, syscall.SIGKILL) // it can have ended, and the next look says so
		}
	}
}

// The kinds of what System V shares between processes, and the options with which ipcrm deletes them.
var shared = map[string]string{"m": "-m", "q": "-q", "s": "-s"}

// Unshare deletes memory, queues and semaphores of System V that no process uses any more. They stay
// until the Mac starts again otherwise, and it has only 32 pieces of such memory for everybody.
func (a *Account) Unshare() error {
	text, err := exec.Command("/usr/bin/ipcs").Output()
	if err != nil {
		return fmt.Errorf("listing the shared memory: %w", err)
	}
	var args []string
	for line := range strings.Lines(string(text)) { // kind, number, key, rights, owner, group
		if f := strings.Fields(line); len(f) == 6 && f[4] == a.Name && shared[f[0]] != "" {
			args = append(args, shared[f[0]], f[1])
		}
	}
	if len(args) == 0 {
		return nil
	}
	if text, err := exec.Command("/usr/bin/ipcrm", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("deleting shared memory: %w: %.200s", err, text)
	}
	return nil
}

// Processes is how many the account has, with those of its services and sessions.
func (a *Account) Processes() (int, error) {
	list, err := unix.SysctlKinfoProcSlice("kern.proc.ruid", a.UID)
	return len(list), err
}

// ticks is how many of the units in which the kernel counts processor time make a second.
var ticks = sync.OnceValues(func() (uint64, error) { return unix.SysctlUint64("hw.tbfrequency") })

// usage is the beginning of rusage_info_v2 (sys/resource.h).
type usage struct {
	_                      [16]byte
	User, System           uint64
	_                      [4]uint64
	Resident, Footprint    uint64
	_                      [2]uint64
	ChildUser, ChildSystem uint64
	_                      [6]uint64
}

// A Use is what processes use.
type Use struct {
	Processes int
	Memory    int64         // as Activity Monitor counts it
	Processor time.Duration // with that of processes that they started and that have ended
}

// Footprint is the memory of a process of this user's.
func Footprint(pid int) (int64, error) {
	var u usage
	if err := ask(pidUsage, pid, usageVersion, unsafe.Pointer(&u), 0); err != nil {
		return 0, fmt.Errorf("the memory of the process %d: %w", pid, err)
	}
	return int64(u.Footprint), nil
}

// Using adds up what the steps' processes use at this moment.
func (a *Account) Using(groups ...Group) (Use, error) {
	step, _, err := a.running(groups)
	if err != nil {
		return Use{}, err
	}
	return sum(step)
}

func sum(step []process) (Use, error) {
	second, err := ticks()
	if err != nil {
		return Use{}, err
	}
	var all Use
	for _, p := range step {
		var u usage
		if ask(pidUsage, p.pid, usageVersion, unsafe.Pointer(&u), 0) != nil {
			continue // it has ended
		}
		all.Processes++
		all.Memory += int64(u.Footprint)
		spent := u.User + u.System + u.ChildUser + u.ChildSystem
		all.Processor += time.Duration(float64(spent) / float64(second) * float64(time.Second))
	}
	return all, nil
}

// A Whole is a Mac on which everything belongs to one step: a virtual machine. This process is the runner
// there, and has all rights.
type Whole struct{ group Group }

// Marker is a file that only the machines have which tugg has made for steps.
const Marker = "/var/db/tugg-machine"

// InMachine refuses every other Mac. The processes that it ends could be a person's.
func InMachine() (*Whole, error) {
	inside, err := unix.SysctlUint32("kern.hv_vmm_present")
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(Marker); err != nil || inside != 1 {
		return nil, errors.New("this Mac is not a virtual machine that tugg has made")
	}
	if os.Getuid() != 0 {
		return nil, errors.New("the runner lacks the rights of an administrator")
	}
	group, err := OwnGroup()
	return &Whole{group}, err
}

// running lists what descends from this process, also through sudo and after it has lost its parent. It
// leaves out this process and those above it, which are the connection.
func (w *Whole) running() ([]process, error) {
	every, err := all()
	if err != nil {
		return nil, err
	}
	above := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !above[pid]; pid = every[pid].parent {
		above[pid] = true
	}
	var step []process
	for _, p := range every {
		if p.pid <= 1 || above[p.pid] {
			continue
		}
		if p.group, err = groupOf(p.pid); err == nil && p.group == w.group {
			step = append(step, p)
		}
	}
	return step, nil
}

// EndAll ends the processes of the step, and returns when none is left. What the step has given to launchd
// goes on until the machine ends.
func (w *Whole) EndAll() error {
	for began := time.Now(); ; time.Sleep(pauseBetweenKills) {
		step, err := w.running()
		if err != nil || len(step) == 0 {
			return err
		}
		if time.Since(began) > endingTime {
			return fmt.Errorf("the process %d (%s) does not end", step[0].pid, pathOf(step[0].pid))
		}
		for _, p := range step {
			_ = syscall.Kill(p.pid, syscall.SIGKILL) // it can have ended, and the next look says so
		}
	}
}

// Using adds up what the step's processes use at this moment.
func (w *Whole) Using() (Use, error) {
	step, err := w.running()
	if err != nil {
		return Use{}, err
	}
	return sum(step)
}
