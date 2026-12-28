package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	// interval is how often the runner looks at the disk and at what the step uses.
	interval = 500 * time.Millisecond

	// quiet is how long the runner waits after the command has ended. A machine that shuts
	// down may ask every process of a container to stop, the command and the runner alike. If
	// the command is faster, its ending would look like one of its own. The wait also lets
	// the last packets be seen.
	quiet = 50 * time.Millisecond
)

// Codes with which the runner ends when the command's own code does not say it.
const (
	exitProblem = 125
	exitStopped = 128 + int(syscall.SIGTERM)
)

// Run runs the step whose container this is, and returns the code to end with. It has to be the
// container's first process: it ends everything else there.
func Run(p Places, out, errOut io.Writer) int {
	say := func(format string, a ...any) { fmt.Fprintf(errOut, "tugg: "+format+"\n", a...) }
	if os.Getpid() != 1 {
		say("The runner works only as the first process of a container.")
		return exitProblem
	}
	// When the engine asks the container to stop, the step has not run to its end. The kernel
	// ends all other processes together with this one, and no record is written.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP)
	go func() { <-stop; os.Exit(exitStopped) }()

	// Without a step, this is not the volume into which one was sent. That one has disappeared,
	// and what happened there is not known, so nothing must be recorded here.
	if _, err := os.Stat(p.step()); err != nil {
		say("There is no step to run: %v", err)
		return exitProblem
	}
	// An attempt is one run. An engine that starts the container again does not get another.
	started, err := os.OpenFile(p.started(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		say("This attempt cannot be started: %v", err)
		return exitProblem
	}
	started.Close()

	end := &Ending{}
	if err := run(p, end, out, errOut); err != nil {
		end.Problem = err.Error()
		say("%s", end.Problem)
	}
	if err := writeJSON(p.ending(), end); err != nil {
		say("How the step ended cannot be recorded: %v", err)
		return exitProblem
	}
	if !end.well() && end.Exit == 0 {
		return exitProblem
	}
	return end.Exit
}

func run(p Places, end *Ending, out, errOut io.Writer) error {
	var step Step
	if err := readJSON(p.step(), &step); err != nil {
		return fmt.Errorf("the step cannot be read: %w", err)
	}
	if err := step.Validate(); err != nil {
		return fmt.Errorf("the step cannot be run: %w", err)
	}
	for _, e := range step.Env {
		name, value, _ := strings.Cut(e, "=")
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("the variable %q cannot be set: %w", name, err)
		}
	}
	who, err := lookUp(step.User)
	if err != nil {
		return fmt.Errorf("the image's user %q cannot be used: %w", step.User, err)
	}
	if who.uid != 0 && os.Getenv("HOME") == "/root" {
		os.Setenv("HOME", who.home)
	}
	if end.Damaged, err = place(p, step.Files, who.uid, who.gid); err != nil {
		return fmt.Errorf("the files cannot be placed: %w", err)
	}
	if len(end.Damaged) > 0 {
		return nil
	}
	for _, dir := range step.Caches {
		if err := os.Chown(dir, who.uid, who.gid); err != nil {
			return fmt.Errorf("the cache cannot be used: %w", err)
		}
	}
	if err := os.Chdir(p.Work); err != nil {
		return fmt.Errorf("the command cannot be started: %w", err)
	}
	if step.Git {
		if err := index(step.Files, who); err != nil {
			return fmt.Errorf("the files cannot be put into a Git index: %w", err)
		}
	}
	dir := filepath.Join(p.Work, step.Dir)
	if err := os.Chdir(dir); err != nil {
		return fmt.Errorf("the command cannot be started: %w", err)
	}
	os.Setenv("PWD", dir)
	return command(p, step, who, end, out, errOut)
}

// index puts the files into a new Git index, if the image has Git.
func index(files []File, who account) error {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil
	}
	var list strings.Builder
	for _, f := range files {
		list.WriteString(f.Path)
		list.WriteByte(0)
	}
	// The paths are given, so files the project ignores but declares are in the index too.
	for _, args := range [][]string{{"init", "--quiet"}, {"update-index", "--add", "-z", "--stdin"}} {
		c := exec.Command(git, args...)
		c.Env = append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=init.defaultBranch", "GIT_CONFIG_VALUE_0=main")
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(who.uid), Gid: uint32(who.gid), Groups: who.groups}}
		if args[0] == "update-index" {
			c.Stdin = strings.NewReader(list.String())
		}
		if text, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w: %.500s", args[0], err, text)
		}
	}
	return nil
}

// command runs the step's command within its limits and fills in how it ended.
func command(p Places, step Step, who account, end *Ending, out, errOut io.Writer) error {
	killedBefore, sure, err := killedForMemory()
	if err != nil {
		return fmt.Errorf("the runner cannot see what the memory limit does: %w", err)
	}
	use, err := newMeter()
	if err != nil {
		return fmt.Errorf("the runner cannot see what the step uses: %w", err)
	}
	full := func() bool {
		var fs syscall.Statfs_t
		return syscall.Statfs(p.Attempt, &fs) == nil && int64(fs.Bavail)*fs.Bsize < step.KeepFree
	}
	if full() {
		end.Limit = Disk
		return nil
	}
	// From here on the note says whether the network was used, also if there is no record later.
	// Without a note, the command was not started. If the first packet cannot be noted, the
	// step must not go on, or it would be run again as one that had not used the network.
	if err := writeJSON(p.network(), Network{}); err != nil {
		return fmt.Errorf("the note about the network cannot be written: %w", err)
	}
	unnoted := make(chan error, 2)
	watched := watch(func(n Network) {
		if err := writeJSON(p.network(), n); err != nil {
			unnoted <- err
		}
	})

	null, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer null.Close()
	log := newLog(out, errOut, step.LogLimit)
	var pipes [2]*os.File
	copied := make(chan struct{}, 2)
	for i, to := range []io.Writer{out, errOut} {
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		pipes[i] = w
		go func() { log.from(r, to); r.Close(); copied <- struct{}{} }()
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	began := time.Now()
	pid, err := syscall.ForkExec(self, append([]string{self, "start", who.String()}, step.Command...), &syscall.ProcAttr{
		Env:   os.Environ(),
		Files: []uintptr{null.Fd(), pipes[0].Fd(), pipes[1].Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	pipes[0].Close()
	pipes[1].Close()
	if err != nil {
		return fmt.Errorf("the command cannot be started: %w", err)
	}

	ended, nobody := make(chan syscall.WaitStatus, 1), make(chan struct{})
	go reap(pid, ended, nobody)
	limit := time.NewTimer(step.TimeLimit)
	defer limit.Stop()
	look := time.NewTicker(interval)
	defer look.Stop()
	var status syscall.WaitStatus
	var problem error
	for running := true; running; {
		select {
		case err := <-unnoted:
			problem = fmt.Errorf("it used the network, which cannot be noted: %w", err)
			killAll()
		case status = <-ended:
			running = false
		case <-limit.C:
			if end.Limit == "" {
				end.Limit = Time
				killAll()
			}
		case <-look.C:
			use.look()
			if end.Limit == "" && full() {
				end.Limit = Disk
				killAll()
			}
			// Without one of its processes the step cannot succeed.
			if killed, _, err := killedForMemory(); err == nil && killed > killedBefore {
				killAll()
			}
		}
	}
	took := time.Since(began)
	// What the command left running ends with it. Then nobody writes to the log.
	<-nobody
	<-copied
	<-copied
	time.Sleep(quiet)

	end.Exit = status.ExitStatus()
	if status.Signaled() {
		end.Exit = 128 + int(status.Signal())
	}
	end.Network = watched()
	end.Usage = use.result(took)
	killed, _, err := killedForMemory()
	if err != nil {
		return fmt.Errorf("the runner cannot see what the memory limit did: %w", err)
	}
	end.Memory, end.Unsure = killed-killedBefore, !sure
	log.finish()
	if problem != nil {
		return problem
	}
	if end.well() {
		if end.Outputs, end.Missing, err = collect(p, step.Outputs); err != nil {
			return fmt.Errorf("the outputs cannot be kept: %w", err)
		}
	}
	return nil
}

// reap takes the endings of all processes, since those that lost their parent belong to the
// first process of a container. When the command itself has ended, it ends the others.
func reap(command int, ended chan<- syscall.WaitStatus, nobody chan<- struct{}) {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			close(nobody)
			return
		}
		if pid == command {
			ended <- status
			killAll()
		}
	}
}

// killAll ends every process of the container but this one, which is the first.
func killAll() { syscall.Kill(-1, syscall.SIGKILL) }

const (
	capNetRaw        = 13
	prCapBsetDrop    = 24
	claimWhenNoSpace = "500"
)

// Start turns this process into the step's command, for the account and without the right to
// watch the network, which the command could also use to send without being noticed. It returns
// only if it fails.
func Start(who string, command []string) (code int, err error) {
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
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prCapBsetDrop, capNetRaw, 0); errno != 0 {
		return exitProblem, fmt.Errorf("giving up the right to watch the network: %w", errno)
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
	path, err := exec.LookPath(command[0])
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return 127, err
		}
		return 126, err
	}
	err = syscall.Exec(path, command, os.Environ())
	return 126, fmt.Errorf("%s: %w", path, err)
}
