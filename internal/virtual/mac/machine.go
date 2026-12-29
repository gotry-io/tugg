//go:build darwin && arm64

package mac

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/virtual/network"
	"github.com/gotry-io/tugg/internal/virtual/relay"
)

const (
	startTime = 70 * time.Second // until its Docker answers, which the machine tries twice
	endTime   = 25 * time.Second // the machine gives its Docker ten
	lookEvery = 2 * time.Second
	silence   = time.Minute // after which a machine that does not answer is ended
	idle      = time.Minute // for a machine that nobody has ended, as when the coordinator is gone
	retry     = 20 * time.Millisecond
)

// A Machine is one virtual machine and the directory with its files:
//
//	data       its disk for everything that its Docker keeps
//	root       its copy of the disk with Linux, new with each start
//	guest      the program for it, as a disk
//	lock       held as long as it runs
//	docker     the socket that leads to its Docker
//	control    the socket for Start, End and Use
//	console    what Linux has said since the start
//	problem    why it could not start, or has ended
type Machine struct {
	Place
	dir string
}

// Machine is the one with this number.
func (p Place) Machine(n int) Machine { return Machine{p, p.at(strconv.Itoa(n))} }

func (m Machine) at(name string) string { return filepath.Join(m.dir, name) }

// A Size is what a machine has at most. It takes the memory only when it uses it.
type Size struct {
	Processors int
	Megabytes  int64
}

// take gets the lock of the machine, unless it runs.
func (m Machine) take() (lock *os.File, ok bool, err error) {
	lock, err = os.OpenFile(m.at("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	// Unlike the other kind of lock, vfkit can inherit this one. So nobody starts a second one with
	// the same disk if this program is killed.
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return lock, true, nil
}

// ErrMissing says that a machine cannot start because something is not there.
var ErrMissing = errors.New("the disk or the program for virtual machines is not there")

// What the program of a machine answers.
const (
	taken   = "taken"
	another = "another has it"
)

// Start returns when the Docker of the machine answers. The function gives the command that starts the
// machine from the disk, if it does not run. From then on the machine belongs to this turn, a word that
// nobody else uses. End does nothing for an earlier one: who asked for that can have been killed, and the
// request arrive when the next step has the machine. So Start gives up when the asker is gone.
func (m Machine) Start(turn, disk string, run func() *exec.Cmd, gone <-chan struct{}) error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	var starting chan error
	for began := time.Now(); ; time.Sleep(retry) {
		select {
		case <-gone:
			return errors.New("nobody waits for the virtual machine any more")
		default:
		}
		if answer, err := m.ask("start " + turn); err == nil && answer == taken {
			return nil
		}
		if starting == nil {
			lock, ok, err := m.take()
			if err != nil {
				return err
			}
			if ok { // otherwise it is starting or ending
				lock.Close()
				if len(m.Missing(disk)) > 0 {
					return ErrMissing
				}
				starting = make(chan error, 1)
				command := run()
				command.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // it goes on without this connection
				if err := command.Start(); err != nil {
					return err
				}
				go func() { starting <- command.Wait() }()
			}
		}
		select {
		case err := <-starting:
			if err != nil {
				return m.why(err)
			}
			starting = nil // somebody else was faster, or it has come to its end already
		default:
		}
		if time.Since(began) > startTime {
			return m.why(errors.New("the virtual machine does not answer"))
		}
	}
}

// Dial connects this program's input and output to the Docker of the machine, which has to run.
func (m Machine) Dial(in io.Reader, out io.Writer) error {
	conn, err := net.Dial("unix", m.at("docker"))
	if err != nil {
		return m.why(errors.New("the virtual machine does not run"))
	}
	return pass(conn.(*net.UnixConn), in, out)
}

// why adds to an error what the machine has said.
func (m Machine) why(err error) error {
	const most = 1500
	for _, name := range []string{"problem", "console"} {
		b, _ := os.ReadFile(m.at(name)) // without it, there is only less to say
		if text := strings.TrimSpace(string(b[max(0, len(b)-most):])); text != "" {
			err = fmt.Errorf("%w: %s", err, text)
		}
	}
	return err
}

func pass(conn *net.UnixConn, in io.Reader, out io.Writer) error {
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, in)
		_ = conn.CloseWrite() // whoever asks can have ended, and Docker then ends the connection
	}()
	_, err := io.Copy(out, conn)
	return err
}

// ask sends a word to the machine's program and returns the answer.
func (m Machine) ask(word string) (string, error) {
	conn, err := net.Dial("unix", m.at("control"))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, word+"\n"); err != nil {
		return "", err
	}
	b, err := io.ReadAll(conn)
	return strings.TrimSpace(string(b)), err
}

// Use is the memory that the machine takes from the Mac, zero if it does not run.
func (m Machine) Use() (int64, error) {
	answer, err := m.ask("use")
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ECONNREFUSED) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	bytes, err := strconv.ParseInt(answer, 10, 64)
	if err != nil {
		return 0, errors.New(answer)
	}
	return bytes, nil
}

// End ends the machine, whatever runs in it, and returns when its memory is free again. With "", it does not
// matter whose turn it is.
func (m Machine) End(turn string) error {
	if _, err := os.Stat(m.dir); err != nil {
		return nil // there never was one
	}
	for began := time.Now(); ; time.Sleep(retry) {
		lock, ok, err := m.take()
		if err != nil {
			return err
		}
		if ok {
			return lock.Close()
		}
		// If there is no answer, it is starting or ending, and the lock says when that is over.
		if answer, _ := m.ask("end " + turn); answer == another {
			return nil
		}
		if time.Since(began) > startTime+endTime {
			return m.why(errors.New("the virtual machine does not end"))
		}
	}
}

// Delete deletes the machine with its disk. All that it has can be made again. One that runs stays.
func (m Machine) Delete() error {
	if _, err := os.Stat(m.dir); err != nil {
		return nil
	}
	lock, ok, err := m.take()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the virtual machine runs")
	}
	defer lock.Close()
	return os.RemoveAll(m.dir)
}

// Run starts the machine for the first turn and stays until it has ended. If it runs already, there is
// nothing to do.
func (m Machine) Run(turn, disk string, size Size) (err error) {
	lock, ok, err := m.take()
	if err != nil || !ok {
		return err
	}
	defer lock.Close()
	problem, err := os.Create(m.at("problem"))
	if err != nil {
		return err
	}
	defer problem.Close()
	defer func() {
		if err != nil {
			fmt.Fprintln(problem, err)
		}
	}()
	// vfkit answers to the network from a socket that it names as seen from its own directory.
	if err := os.Chdir(m.dir); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	for _, old := range []string{"root", "guest", "docker", "control", "network", "console", "in-docker", "in-control", "vfkit-*.sock"} {
		all, err := filepath.Glob(old)
		for _, one := range all {
			err = errors.Join(err, os.Remove(one))
		}
		if err != nil {
			return err
		}
	}
	guest, err := m.guest()
	if err != nil {
		return err
	}
	if err := errors.Join(macos.Clone(guest, m.at("guest")), round(m.at("guest")), macos.Clone(m.Place.at(disks+disk, "disk"), m.at("root")), m.data()); err != nil {
		return err
	}
	if err := connect(ctx, m.at("network")); err != nil {
		return fmt.Errorf("the network of the virtual machine: %w", err)
	}
	calls, err := net.Listen("unix", m.at("in-control"))
	if err != nil {
		return err
	}
	defer calls.Close()
	has, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return err
	}
	from := filepath.Join("..", disks+disk)
	command := exec.Command(m.Place.at(vfkit), "--log-level", "error",
		"--cpus", strconv.Itoa(size.Processors), "--memory", strconv.FormatInt(min(size.Megabytes, int64(has>>20)), 10),
		"--bootloader", "linux,kernel="+from+"/kernel,initrd="+from+"/initramfs,cmdline=\"console=hvc0 root=/dev/vda rootfstype=ext4 rw modules=ext4,virtio_blk quiet\"",
		"--device", "virtio-blk,path=root", "--device", "virtio-blk,path=data", "--device", "virtio-blk,path=guest",
		"--device", "virtio-net,unixSocketPath=network,mac="+network.Address,
		"--device", "virtio-rng",
		"--device", "virtio-serial,logFilePath=console",
		"--device", fmt.Sprintf("virtio-vsock,port=%d,socketURL=%s,connect", relay.PortDocker, m.at("in-docker")),
		"--device", fmt.Sprintf("virtio-vsock,port=%d,socketURL=%s,listen", relay.PortControl, m.at("in-control")),
	)
	command.Dir, command.Stdout, command.Stderr, command.ExtraFiles = m.dir, problem, problem, []*os.File{lock}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	r := &running{Machine: m, turn: turn, quiet: time.Now(), use: footprint(m.at("data")), end: make(chan struct{})}
	watching := make(chan error, 1)
	go func() { watching <- r.watch(ctx, calls.(*net.UnixListener)) }()
	select {
	case err := <-ended:
		return fmt.Errorf("the virtual machine has ended: %w", errors.Join(err, errors.New("nobody had asked for that")))
	case err = <-watching:
	case <-r.end:
	case <-stop:
	}
	// Nobody gets a new connection, and the next one to ask waits for the lock.
	r.close()
	if err == nil && r.control != nil {
		r.say("end")
	}
	select {
	case <-ended:
	case <-time.After(endTime):
		_ = command.Process.Kill()
		<-ended
	}
	return err
}

// round makes the length of a file one that a disk can have.
func round(name string) error {
	const sector = 4096
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	return os.Truncate(name, (info.Size()+sector-1)/sector*sector)
}

// data makes the disk for the data if there is none. It is as large as the one of the Mac and takes
// only the space of what is in it. The machine learns how much of that is free.
func (m Machine) data() error {
	f, err := os.OpenFile(m.at("data"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		var fs unix.Statfs_t
		if err := unix.Statfs(m.dir, &fs); err != nil {
			return err
		}
		if err := f.Truncate(int64(fs.Blocks) * int64(fs.Bsize) >> 20 << 20); err != nil {
			return err
		}
	}
	return nil
}

// running is a machine that runs, as its own process sees it.
type running struct {
	Machine
	use     func() (int64, error)
	end     chan struct{} // closed when the one whose turn it is asks for the end
	control net.Conn      // to the machine
	answers *bufio.Reader

	mu        sync.Mutex
	turn      string
	listeners []net.Listener
	users     int       // connections to its Docker
	quiet     time.Time // since when there is none, and no container
}

func (r *running) say(words string) { fmt.Fprintln(r.control, words) }

// look tells the machine the time and how much space is left, and learns how many containers run.
func (r *running) look() (containers int, err error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(r.dir, &fs); err != nil {
		return 0, err
	}
	if err := r.control.SetDeadline(time.Now().Add(silence)); err != nil {
		return 0, err
	}
	r.say(fmt.Sprintf("look %d %d", time.Now().UnixNano(), int64(fs.Bavail)*int64(fs.Bsize)))
	line, err := r.answers.ReadString('\n')
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return 0, errors.New(strings.TrimSpace(line))
	}
	return n, nil
}

// watch opens the sockets as soon as the machine calls. It returns nil when nobody has used the
// machine for a while, and an error if it does not answer.
func (r *running) watch(ctx context.Context, calls *net.UnixListener) (err error) {
	if err := calls.SetDeadline(time.Now().Add(startTime)); err != nil {
		return err
	}
	if r.control, err = calls.Accept(); err != nil {
		return fmt.Errorf("the virtual machine does not start: %w", err)
	}
	r.answers = bufio.NewReader(r.control)
	if _, err := r.look(); err != nil {
		return fmt.Errorf("the virtual machine does not answer: %w", err)
	}
	if err := errors.Join(r.serve("docker", r.connect), r.serve("control", r.obey)); err != nil {
		return err
	}
	for {
		select {
		case <-time.After(lookEvery):
		case <-ctx.Done():
			return ctx.Err()
		}
		n, err := r.look()
		if err != nil {
			return fmt.Errorf("the virtual machine does not answer any more: %w", err)
		}
		r.mu.Lock()
		if n > 0 || r.users > 0 {
			r.quiet = time.Now()
		}
		over := time.Since(r.quiet) > idle
		r.mu.Unlock()
		if over {
			return nil
		}
	}
}

// serve listens on a socket that only this user can open.
func (r *running) serve(name string, each func(*net.UnixConn)) error {
	l, err := net.Listen("unix", r.at(name))
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.listeners = append(r.listeners, l)
	r.mu.Unlock()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return // it was closed
			}
			go each(conn.(*net.UnixConn))
		}
	}()
	return os.Chmod(r.at(name), 0o600)
}

func (r *running) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.listeners {
		l.Close()
	}
}

func (r *running) connect(from *net.UnixConn) {
	to, err := net.Dial("unix", r.at("in-docker"))
	if err != nil {
		from.Close()
		return
	}
	count := func(n int) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.users += n
		r.quiet = time.Now()
	}
	count(1)
	defer count(-1)
	relay.Pass(from, to)
}

func (r *running) obey(from *net.UnixConn) {
	defer from.Close()
	line, _ := bufio.NewReader(from).ReadString('\n')
	what, turn, _ := strings.Cut(strings.TrimSpace(line), " ")
	if what == "use" {
		if bytes, err := r.use(); err != nil {
			fmt.Fprintln(from, err)
		} else {
			fmt.Fprintln(from, bytes)
		}
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.end:
		return // it is nobody's any more, and whoever wants it waits for the lock
	default:
	}
	switch {
	case what == "start":
		r.turn, r.quiet = turn, time.Now()
		fmt.Fprintln(from, taken)
	case what == "whose":
		fmt.Fprintln(from, r.turn)
	case what == "end" && turn != "" && turn != r.turn:
		fmt.Fprintln(from, another)
	case what == "end":
		close(r.end)
	}
}
