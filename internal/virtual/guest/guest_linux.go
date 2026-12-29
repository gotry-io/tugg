// Package guest is tugg's part inside a virtual machine (docs/design/virtual-machines.md). It starts
// the Docker there, connects the Mac to it, and turns the machine off.
package guest

import (
	"bufio"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/virtual/relay"
)

//go:embed start.sh
var start string

//go:embed disk.sh
var disk string

const (
	socket    = "/run/docker.sock"
	data      = "/var/lib/docker"
	log       = "/var/log/dockerd.log"
	startTime = 30 * time.Second
	endTime   = 10 * time.Second
	// silence is how long the machine goes on when nothing more comes from the Mac, where somebody has
	// ended tugg's part. Nobody would turn it off otherwise.
	silence = time.Minute
)

// Run does everything the machine is for. When it returns, the machine is to be turned off with Off.
func Run() error {
	os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	if err := errors.Join(script(start), script(disk, data)); err != nil {
		return err
	}
	docker, ended, err := startDocker()
	if err != nil { // a power cut can have left data that it does not understand
		if again := script(disk, data, "new"); again != nil {
			return errors.Join(err, again)
		}
		docker, ended, err = startDocker()
	}
	if err != nil {
		return err
	}
	docks, err := listen(relay.PortDocker)
	if err != nil {
		return err
	}
	mac, err := call(relay.PortControl)
	if err != nil {
		return err
	}
	m := &machine{heard: time.Now(), end: make(chan struct{})}
	go docks.each(connect)
	go m.obey(mac)
	for m.wanted() {
		select {
		case err := <-ended:
			return fmt.Errorf("the Docker of the virtual machine has ended: %w: %s", errors.Join(err, errors.New("nobody had asked for that")), runner.LastWords(log))
		case <-m.end:
		case <-time.After(silence / 10):
		}
	}
	if err := docker.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case <-ended:
		err = script(disk, data, "done")
	case <-time.After(endTime): // it may still be writing, so this is like a machine that was cut off
		err = errors.New("the Docker of the virtual machine did not end in time")
	}
	return errors.Join(err, exec.Command("fstrim", data).Run()) // gives the space of deleted files back to the Mac
}

func script(text string, args ...string) error {
	c := exec.Command("sh", append([]string{"-s"}, args...)...)
	c.Stdin = strings.NewReader(text)
	if said, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("preparing the machine: %w: %s", err, said)
	}
	return nil
}

func startDocker() (docker *exec.Cmd, ended <-chan error, err error) {
	// Containers may open as many files as their Docker. The kernel allows its first program 4,096, and
	// systemd a service 524,288.
	docker = exec.Command("sh", "-c", "echo 0 > /sys/fs/cgroup/tugg/cgroup.procs; ulimit -Hn 524288; exec dockerd --log-level warn --data-root "+data+" -H unix://"+socket)
	if ended, err = runner.StartDocker(docker, socket, log, startTime); err != nil {
		err = fmt.Errorf("the Docker of the virtual machine: %w", err)
	}
	return docker, ended, err
}

// connect passes a connection on to Docker.
func connect(from *os.File) {
	to, err := net.Dial("unix", socket)
	if err != nil {
		from.Close()
		return
	}
	relay.Pass(to.(*net.UnixConn), from)
}

type machine struct {
	end  chan struct{} // closed when the Mac asks for the end
	once sync.Once

	mu    sync.Mutex
	heard time.Time
}

// wanted says whether the machine is to go on.
func (m *machine) wanted() bool {
	select {
	case <-m.end:
		return false
	default:
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Since(m.heard) < silence
}

// obey does what the Mac asks for. Each line is a question:
//
//	look <the time> <free bytes on the Mac's disk>    how many containers run
//	end                                               the machine turns itself off, and gives no answer
func (m *machine) obey(from *os.File) {
	defer from.Close()
	for lines := bufio.NewScanner(from); lines.Scan(); {
		m.mu.Lock()
		m.heard = time.Now()
		m.mu.Unlock()
		words := strings.Fields(lines.Text())
		if len(words) == 3 && words[0] == "look" {
			now, err1 := strconv.ParseInt(words[1], 10, 64)
			free, err2 := strconv.ParseInt(words[2], 10, 64)
			n, err := containers()
			if err := errors.Join(err1, err2, err); err != nil {
				fmt.Fprintf(from, "error %v\n", err)
				continue
			}
			setClock(now)
			leave(free)
			fmt.Fprintf(from, "%d\n", n)
		} else if len(words) == 1 && words[0] == "end" {
			m.once.Do(func() { close(m.end) })
		}
	}
}

// containers counts those that run.
func containers() (n int, err error) {
	all, err := os.ReadDir("/sys/fs/cgroup/docker")
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil // there was none yet
	}
	for _, one := range all {
		if one.IsDir() {
			n++
		}
	}
	return n, err
}

// setClock sets the clock if it is wrong. It stands still while the Mac sleeps.
func setClock(now int64) {
	const slight = time.Second
	if d := time.Since(time.Unix(0, now)); d > slight || d < -slight {
		at := syscall.NsecToTimeval(now)
		_ = syscall.Settimeofday(&at) // a wrong clock is no reason to end what runs
	}
}

// leave makes the disk for Docker look as full as that of the Mac, which has all of it. So steps
// notice in time that there is no more space, and nothing is written that the Mac cannot keep.
func leave(free int64) {
	const usual = 4096 // which ext4 reserves for itself
	var fs syscall.Statfs_t
	if syscall.Statfs(data, &fs) != nil || fs.Bsize == 0 {
		return
	}
	reserve := max(usual, int64(fs.Bfree)-free/fs.Bsize)
	_ = os.WriteFile("/sys/fs/ext4/vdb/reserved_clusters", []byte(strconv.FormatInt(reserve, 10)), 0)
}

// Off turns the machine off at once, after writing everything to the disk.
func Off() {
	syscall.Sync()
	_ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
