// Command probe is what the tests of an engine run as a step. It needs nothing of the image.
package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := probe(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(99)
	}
}

func probe(what string, args []string) error {
	switch what {
	case "exit":
		code, err := strconv.Atoi(args[0])
		if err != nil {
			return err
		}
		os.Exit(code)
	case "signal":
		return syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "sleep":
		fmt.Println("ready")
		time.Sleep(time.Hour)
	case "polite": // ends with success when it is asked to stop
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM)
		fmt.Println("ready")
		<-stop
		os.Exit(0)
	case "stop with the runner":
		return syscall.Kill(1, syscall.SIGTERM)
	case "orphan": // leaves a process behind that holds the outputs open
		c := exec.Command(self(), "sleep")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		return c.Start()
	case "count":
		return count(args)
	case "eat": // a child runs out of memory, and nobody minds
		if len(args) > 0 {
			var all [][]byte
			for len(all) < 1<<20 {
				all = append(all, bytes.Repeat([]byte{1}, 1<<20))
			}
			return fmt.Errorf("%d MB, and no end", len(all))
		}
		err := exec.Command(self(), "eat", "all").Run()
		fmt.Println("the child ended:", err)
	case "starve": // the same, and there is a lot left to do
		err := exec.Command(self(), "eat", "all").Run()
		fmt.Println("the child ended:", err)
		time.Sleep(time.Hour)
	case "grow":
		return grow(args)
	case "look":
		return look()
	case "spy": // looks as a filter of Git
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			return err
		}
		return note()
	case "init": // of Git, whose name this program can have
		return note()
	case "update-index":
		_, err := io.Copy(io.Discard, os.Stdin)
		return err
	case "seen":
		b, err := os.ReadFile("note")
		fmt.Printf("%s", b)
		return err
	case "harm": // changes a file and keeps its length
		b, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		b[0]++
		return os.WriteFile(args[0], b, 0o644)
	case "leave":
		return leave()
	case "found":
		return found()
	case "absent": // of what leave has left
		for _, name := range places {
			if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s: %v", name, err)
			}
		}
	case "add": // a word to a file, and says what was in it
		return add(args[0], args[1])
	case "network":
		return network(args)
	case "fill": // files, each with so many MB that nothing makes smaller
		return fill(args)
	case "limit":
		for _, name := range []string{"memory.max", "memory/memory.limit_in_bytes"} { // of both versions of cgroups
			if b, err := os.ReadFile("/sys/fs/cgroup/" + name); err == nil {
				fmt.Printf("%s: %s\n", name, b)
			}
		}
	case "burn":
		return burn(args)
	case "write":
		if err := os.MkdirAll("out/deep", 0o755); err != nil {
			return err
		}
		return errors.Join(os.WriteFile("out/a", []byte("a"), 0o755), os.WriteFile("out/deep/b", []byte("b"), 0o644), os.Symlink("a", "out/c"))
	case "rights":
		return rights()
	case "containers":
		return containers(args)
	case "inside":
		return inside(args)
	default:
		return fmt.Errorf("unknown: %s", what)
	}
	return nil
}

// note writes down what this process can see and do.
func note() error {
	w, err := os.Create("note")
	if err != nil {
		return err
	}
	os.Stdout = w
	return errors.Join(look(), w.Close())
}

// count writes numbered lines, with a pause after every so many.
func count(args []string) error {
	lines, err := strconv.Atoi(args[0])
	if err != nil {
		return err
	}
	every, err := strconv.Atoi(args[1])
	if err != nil {
		return err
	}
	for i := range lines {
		fmt.Println("line", i)
		if i%every == every-1 {
			fmt.Fprintln(os.Stderr, "error", i)
			time.Sleep(50 * time.Millisecond)
		}
	}
	return nil
}

// files shows the files in this directory.
func files() error {
	return filepath.WalkDir(".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		to, _ := os.Readlink(name)
		fmt.Printf("file %s %v %d %s\n", name, info.Mode(), info.ModTime().UnixNano(), to)
		return nil
	})
}

func self() string {
	name, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return name
}

func leave() error {
	for _, name := range places {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(name, []byte("left"), 0o640); err != nil {
			return err
		}
	}
	return nil
}

func fill(words []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	for pair := range slices.Chunk(words, 2) {
		megabytes, err := strconv.ParseInt(pair[0], 10, 64)
		if err != nil {
			return err
		}
		name := pair[1]
		if at, ok := strings.CutPrefix(name, "~/"); ok {
			name = filepath.Join(home, at)
		}
		f, err := os.Create(name)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, rand.Reader, megabytes<<20)
		if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
			return err
		}
	}
	return nil
}

// found expects what leave left, and changes it. Another attempt must not notice.
func found() error {
	for _, name := range places {
		b, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if string(b) != "left" {
			return fmt.Errorf("%s contains %q", name, b)
		}
		if err := os.WriteFile(name, []byte("changed"), 0o640); err != nil {
			return err
		}
	}
	return nil
}

func add(name, word string) error {
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Println("nothing")
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		return os.WriteFile(name, []byte(word), 0o644)
	}
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return os.WriteFile(name, []byte(string(b)+" "+word), 0o644)
}

// network does what the names say, in order. That something fails is no error: the test asks
// what the runner has seen.
func network(what []string) error {
	for _, one := range what {
		var err error
		switch one {
		case "nothing":
			time.Sleep(time.Second)
		case "inside4":
			err = talk("127.0.0.1:0")
		case "inside6":
			if err = talk("[::1]:0"); errors.Is(err, syscall.EADDRNOTAVAIL) {
				err = nil // this container has only IPv4
			}
		case "own":
			err = talk(own() + ":0")
		case "name":
			_, err = net.LookupHost("tugg.example.com")
		case "udp":
			var c net.Conn
			if c, err = net.Dial("udp", "192.0.2.1:9"); err == nil {
				_, err = c.Write([]byte("x"))
				c.Close()
			}
		case "tcp":
			var c net.Conn
			if c, err = net.DialTimeout("tcp", "192.0.2.1:9", 200*time.Millisecond); err == nil {
				c.Close()
			}
		default:
			return fmt.Errorf("unknown: %s", one)
		}
		fmt.Println(one+":", err)
		if strings.HasPrefix(one, "inside") && err != nil {
			return err
		}
	}
	return nil
}

func own() string {
	addresses, _ := net.InterfaceAddrs()
	i := slices.IndexFunc(addresses, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && !n.IP.IsLoopback() && n.IP.To4() != nil
	})
	if i < 0 {
		return "127.0.0.1"
	}
	return addresses[i].(*net.IPNet).IP.String()
}

// talk sends 100 MB to a server in this process.
func talk(address string) error {
	const size = 100 << 20
	l, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, 1<<20)
		for range size / len(b) {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		return err
	}
	defer c.Close()
	n, err := io.Copy(io.Discard, c)
	if n != size {
		return errors.Join(err, fmt.Errorf("%d bytes arrived", n))
	}
	return err
}

// grow holds some memory, and lets the kernel keep some files in memory. After three seconds it holds
// more, uses all of it, and goes on for a second. The arguments are in MB.
func grow(args []string) error {
	var mb [3]int
	for i := range mb {
		var err error
		if mb[i], err = strconv.Atoi(args[i]); err != nil {
			return err
		}
	}
	if runtime.GOOS == "linux" && !swaps() {
		fmt.Println("no swap space")
	}
	var held [][]byte
	hold := func(n int) {
		for len(held) < n {
			held = append(held, bytes.Repeat([]byte{byte(len(held))}, 1<<20))
		}
	}
	hold(mb[0])
	file, err := os.Create("file")
	if err != nil {
		return err
	}
	defer file.Close()
	for range mb[1] {
		if _, err := file.Write(held[0]); err != nil {
			return err
		}
	}
	if err := file.Sync(); err != nil { // before that, the kernel cannot give it up
		return err
	}
	fmt.Println("ready")
	time.Sleep(3 * time.Second)
	hold(mb[2])
	for i, one := range held {
		if one[len(one)-1] != byte(i) {
			return errors.New("the memory has changed")
		}
	}
	time.Sleep(time.Second)
	runtime.KeepAlive(held)
	return nil
}

// swaps says whether the machine has swap space and counts who uses it.
func swaps() bool {
	b, _ := os.ReadFile("/proc/meminfo")
	_, rest, _ := strings.Cut(string(b), "SwapTotal:")
	total, _, _ := strings.Cut(strings.TrimSpace(rest), " ")
	_, err := os.Stat("/sys/fs/cgroup/memory.swap.max")
	_, older := os.Stat("/sys/fs/cgroup/memory/memory.memsw.limit_in_bytes")
	return total != "0" && (err == nil || older == nil)
}

// burn keeps two processors busy for two seconds, as far as others leave them, and holds 200 MB.
// It says how much processor time it had.
func burn(args []string) error {
	lasting := 2 * time.Second
	if len(args) > 0 {
		var err error
		if lasting, err = time.ParseDuration(args[0]); err != nil {
			return err
		}
	}
	held := bytes.Repeat([]byte{1}, 200<<20)
	fmt.Println("ready")
	end := time.Now().Add(lasting)
	done := make(chan int)
	for range 2 {
		go func() {
			n := 0
			for time.Now().Before(end) {
				n++
			}
			done <- n
		}()
	}
	<-done
	<-done
	runtime.KeepAlive(held)
	var had syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &had); err != nil {
		return err
	}
	fmt.Println(time.Duration(had.Utime.Nano() + had.Stime.Nano()))
	return nil
}
