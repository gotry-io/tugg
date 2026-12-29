package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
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

// A cage is what a step runs in: a container, or the sandbox of a Mac. It has what depends on the
// system. The kernel does most of it for a container, and the runner itself does it on a Mac.
type cage interface {
	// account finds what the command runs as, by the name that the image has for it, and gives it
	// the directories that are volumes.
	account(name string, volumes []string) (account, error)
	// docker starts a Docker for this step alone, and returns when it answers.
	docker(p Places) error
	// start is the program that turns into a command of the step's, inside the cage.
	start(step Step, command []string, who account) ([]string, error)
	// end ends every process of the step, and returns when none is left.
	end() error
	// reaches says whether the step itself can have left something at a path. The runner, which keeps
	// the outputs, can reach more.
	reaches(path string) bool

	// watch notes from now on what leaves the cage. It calls first with the first packet, at once.
	// The function it returns says what was seen.
	watch(step Step, first func(Network)) func() Network
	// use is the processor time that was used so far, and the memory in use at this moment: also what
	// was swapped out, and without what the kernel gives up when it needs the space.
	use() (processor time.Duration, held int64, err error)
	// free is how many bytes are left on the worker's disk, on which the attempt is.
	free(p Places) (int64, error)
	// killedForMemory counts the processes that the memory limit has ended. Not every kernel says it.
	killedForMemory() (n int64, sure bool, err error)
}

// runIn runs a step in a cage that has nothing else, and returns the code to end with.
func runIn(c cage, p Places, out, errOut io.Writer) int {
	say := func(format string, a ...any) { fmt.Fprintf(errOut, "tugg: "+format+"\n", a...) }
	// When the engine asks the runner to stop, the step has not run to its end. All other processes
	// end together with this one, and no record is written.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP)
	go func() { <-stop; os.Exit(exitStopped) }()

	// Without a step, this is not the volume into which one was sent. That one has disappeared,
	// and what happened there is not known, so nothing must be recorded here.
	if _, err := os.Stat(p.step()); err != nil {
		say("There is no step to run: %v", err)
		return exitProblem
	}
	if err := Claim(p); err != nil {
		say("%v", err)
		return exitProblem
	}

	end := &Ending{}
	if err := run(c, p, end, out, errOut); err != nil {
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

func run(c cage, p Places, end *Ending, out, errOut io.Writer) error {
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
	who, err := c.account(step.User, step.Caches)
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
	if err := os.Chdir(p.Work); err != nil {
		return fmt.Errorf("the command cannot be started: %w", err)
	}
	if step.Git {
		if err := index(c, step, who); err != nil {
			return fmt.Errorf("the files cannot be put into a Git index: %w", err)
		}
	}
	dir := filepath.Join(p.Work, step.Dir)
	if err := os.Chdir(dir); err != nil {
		return fmt.Errorf("the command cannot be started: %w", err)
	}
	os.Setenv("PWD", dir)
	if step.Containers {
		if err := c.docker(p); err != nil {
			return fmt.Errorf("a Docker for the step cannot be started: %w", err)
		}
	}
	return command(c, p, step, who, end, out, errOut)
}

// index puts the files into a new Git index, if the image has Git. What Git does is up to settings,
// which the environment can bring along, so it runs in the cage like the command.
func index(c cage, step Step, who account) error {
	if _, err := exec.LookPath("git"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), step.TimeLimit)
	defer cancel()
	var list strings.Builder
	for _, f := range step.Files {
		list.WriteString(f.Path)
		list.WriteByte(0)
	}
	// The paths are given, so files the project ignores but declares are in the index too.
	for _, args := range [][]string{{"init", "--quiet"}, {"update-index", "--add", "-z", "--stdin"}} {
		start, err := c.start(step, append([]string{"git"}, args...), who)
		if err != nil {
			return err
		}
		git := exec.CommandContext(ctx, start[0], start[1:]...)
		git.WaitDelay = time.Second // for what Git has started
		git.Env = append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=init.defaultBranch", "GIT_CONFIG_VALUE_0=main")
		if args[0] == "update-index" {
			git.Stdin = strings.NewReader(list.String())
		}
		text, err := git.CombinedOutput()
		if ctx.Err() != nil {
			return fmt.Errorf("git %s takes longer than the step may: %.500s", args[0], text)
		}
		if err != nil {
			return fmt.Errorf("git %s: %w: %.500s", args[0], err, text)
		}
	}
	return nil
}

// command runs the step's command within its limits and fills in how it ended.
func command(c cage, p Places, step Step, who account, end *Ending, out, errOut io.Writer) error {
	killedBefore, sure, err := c.killedForMemory()
	if err != nil {
		return fmt.Errorf("the runner cannot see what the memory limit does: %w", err)
	}
	use, err := newMeter(c)
	if err != nil {
		return fmt.Errorf("the runner cannot see what the step uses: %w", err)
	}
	full := func() bool {
		free, err := c.free(p)
		return err == nil && free < step.KeepFree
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
	watched := c.watch(step, func(n Network) {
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
	start, err := c.start(step, step.Command, who)
	if err != nil {
		return err
	}
	began := time.Now()
	pid, err := syscall.ForkExec(start[0], start, &syscall.ProcAttr{
		Env:   os.Environ(),
		Files: []uintptr{null.Fd(), pipes[0].Fd(), pipes[1].Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	pipes[0].Close()
	pipes[1].Close()
	if err != nil {
		return fmt.Errorf("the command cannot be started: %w", err)
	}

	ended, nobody := make(chan syscall.WaitStatus, 1), make(chan error, 1)
	go func() { nobody <- reap(c, pid, ended) }()
	// The wait for the command goes on if this fails, up to the end that reap brings about.
	kill := func() { _ = c.end() }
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
			kill()
		case status = <-ended:
			running = false
		case <-limit.C:
			if end.Limit == "" {
				end.Limit = Time
				kill()
			}
		case <-look.C:
			use.look()
			if end.Limit == "" && full() {
				end.Limit = Disk
				kill()
			}
			// Without one of its processes the step cannot succeed.
			if killed, _, err := c.killedForMemory(); err == nil && killed > killedBefore {
				kill()
			}
		}
	}
	took := time.Since(began)
	// What the command left running ends with it. Then nobody writes to the log.
	if err := <-nobody; err != nil {
		return fmt.Errorf("what the command left running cannot be ended: %w", err)
	}
	<-copied
	<-copied
	time.Sleep(quiet)

	end.Exit = status.ExitStatus()
	if status.Signaled() {
		end.Exit = 128 + int(status.Signal())
	}
	end.Network = watched()
	end.Usage = use.result(took)
	killed, _, err := c.killedForMemory()
	if err != nil {
		return fmt.Errorf("the runner cannot see what the memory limit did: %w", err)
	}
	end.Memory, end.Unsure = killed-killedBefore, !sure
	log.finish()
	if problem != nil {
		return problem
	}
	if end.well() {
		if end.Outputs, end.Missing, err = collect(p, step.Outputs, c.reaches); err != nil {
			return fmt.Errorf("the outputs cannot be kept: %w", err)
		}
	}
	return nil
}

// OnDisk is how many bytes are left on the disk that a directory is on, and how many it has.
func OnDisk(dir string) (free, all int64, err error) {
	var fs syscall.Statfs_t
	err = syscall.Statfs(dir, &fs)
	return int64(fs.Bavail) * int64(fs.Bsize), int64(fs.Blocks) * int64(fs.Bsize), err
}

// reap takes the endings of the runner's children. In a container those are all processes in the
// end, since what has lost its parent belongs to the first process. When the command itself has
// ended, reap ends the others.
func reap(c cage, command int, ended chan<- syscall.WaitStatus) (problem error) {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return problem
		}
		if pid == command {
			ended <- status
			problem = c.end()
		}
	}
}

// become turns this process into the step's command. It returns only if that fails.
func become(command []string) (code int, err error) {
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
