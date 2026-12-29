package runner

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// container is the cage on Linux. The runner is its first process and runs as root.
type container struct {
	divided bool // the processes of the step are in a group of their own, beside those of its containers
}

var _ cage = (*container)(nil)

// Run runs the step whose container this is, and returns the code to end with. It has to be the
// container's first process: it ends everything else there.
func Run(p Places, out, errOut io.Writer) int {
	if os.Getpid() != 1 {
		fmt.Fprintln(errOut, "tugg: The runner works only as the first process of a container.")
		return exitProblem
	}
	return runIn(&container{}, p, out, errOut)
}

func (*container) account(name string, volumes []string) (account, error) {
	who, err := lookUp("/etc", name)
	if err != nil {
		return who, err
	}
	for _, dir := range volumes {
		if err := os.Chown(dir, who.uid, who.gid); err != nil {
			return who, err
		}
	}
	return who, nil
}

func (*container) start(step Step, command []string, who account) ([]string, error) {
	self, err := os.Executable()
	how := "start"
	if step.Containers {
		how = WithAllRights
	}
	return append([]string{self, how, who.String()}, command...), err
}

// WithAllRights is how a command starts that has a virtual machine of its own.
const WithAllRights = "start-with-all-rights"

// reaches is true, because a container has nothing that is not the step's.
func (*container) reaches(string) bool { return true }

func (*container) free(p Places) (int64, error) {
	free, _, err := OnDisk(p.Attempt)
	return free, err
}

// end ends every process but this one, which is the first and gets the endings of all others.
func (*container) end() error {
	_ = syscall.Kill(-1, syscall.SIGKILL) // it fails if there is none
	return nil
}

const (
	capNetRaw        = 13
	prCapBsetDrop    = 24
	claimWhenNoSpace = "500"
)

// Start turns this process into the step's command, for the account. Unless it is to have all rights,
// it loses that to watch the network, which it could also use to send without being noticed. Start
// returns only if it fails.
func Start(who string, all bool, command []string) (code int, err error) {
	account, err := parseAccount(who)
	if err != nil {
		return exitProblem, err
	}
	// The rights below belong to a thread, and the one that calls exec passes on its own.
	runtime.LockOSThread()
	// When memory is short, the kernel ends the command before the runner, and before the
	// services of the machine's owner.
	if err := os.WriteFile("/proc/self/oom_score_adj", []byte(claimWhenNoSpace), 0); err != nil {
		return exitProblem, err
	}
	if !all {
		if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prCapBsetDrop, capNetRaw, 0); errno != 0 {
			return exitProblem, fmt.Errorf("giving up the right to watch the network: %w", errno)
		}
	}
	groups := account.groups
	var first unsafe.Pointer
	if len(groups) > 0 {
		first = unsafe.Pointer(&groups[0])
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_SETGROUPS, uintptr(len(groups)), uintptr(first), 0); errno != 0 {
		return exitProblem, fmt.Errorf("setting the groups: %w", errno)
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_SETRESGID, uintptr(account.gid), uintptr(account.gid), uintptr(account.gid)); errno != 0 {
		return exitProblem, fmt.Errorf("setting the group: %w", errno)
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_SETRESUID, uintptr(account.uid), uintptr(account.uid), uintptr(account.uid)); errno != 0 {
		return exitProblem, fmt.Errorf("setting the user: %w", errno)
	}
	return become(command)
}
