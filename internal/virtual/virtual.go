// Package virtual reaches tugg's part on a Mac, which starts virtual machines for steps that run
// containers themselves (docs/design/virtual-machines.md). It brings that part there, and knows how the
// disk is made from which the machines start.
package virtual

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/runner"
)

// Image is that of Docker itself. The disk is made from it, in a container on the machine that needs it.
const Image = "docker:29.10.2-dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c"

//go:embed disk.sh
var recipe string

const diskFile = "linux.tar.gz" // which the recipe writes

// Disk is the step that makes the disk. Its only output is what Put wants.
func Disk() runner.Step {
	return runner.Step{
		Command: []string{"sh", "-c", recipe}, Outputs: []string{diskFile},
		TimeLimit: 10 * time.Minute, LogLimit: 1 << 20, KeepFree: 5 << 30,
	}
}

// disk tells the disk of this version of tugg from others.
var disk = checksum([]byte(Image), []byte(recipe))[:16]

func checksum(parts ...[]byte) string {
	h := sha256.New()
	for _, one := range parts {
		h.Write(one)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ErrFailed says that the Mac answers and could not do what it was asked for.
var ErrFailed = errors.New("the Mac could not do it")

// ErrLacking says that something is not there without which no virtual machine starts. Missing names it.
var ErrLacking = errors.New("the Mac has no disk for virtual machines yet, or no program for them")

// What can be missing.
const (
	MissingDisk    = "disk"
	MissingProgram = "vfkit"
)

// A Shell prepares a script to run on the Mac. It is one line without single quotes.
type Shell func(ctx context.Context, script string) *exec.Cmd

// A Host is a machine that can perhaps start virtual ones, and a connection to it.
type Host struct {
	shell Shell
	files map[string][]byte // its programs: one for the Mac, and one for the virtual machines
	sum   string
	dir   string

	mu    sync.Mutex
	there bool // the programs are
}

// New uses the account that a shell belongs to. The first program is for the Mac, and the second one for the
// virtual machines. The installation keeps apart what several installations of tugg place there.
func New(installation string, shell Shell, program, guest []byte) *Host {
	return &Host{
		shell: shell, files: map[string][]byte{"tugg-virtual": program, "guest": guest}, sum: checksum(program, guest),
		dir: "$HOME/.tugg/" + installation,
	}
}

// can is a script that writes how much memory a machine has that can start virtual ones, or zero. vfkit needs
// macOS 13.
const can = `if [ "$(uname -sm)" = "Darwin arm64" ] && [ "$(sysctl -n kern.hv_support)" = 1 ] && [ "$(sw_vers -productVersion | cut -d . -f 1)" -ge 13 ]; then sysctl -n hw.memsize; else echo 0; fi`

// Memory is that of the machine if it can start virtual ones, and otherwise zero.
func (h *Host) Memory(ctx context.Context) (int64, error) {
	text, err := h.run(ctx, nil, can)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("asking a machine for its memory, it answers %.200q", text)
	}
	return n, nil
}

// run runs a script and returns what it writes.
func (h *Host) run(ctx context.Context, in io.Reader, script string) (string, error) {
	c := h.shell(ctx, script)
	var complaint bytes.Buffer
	c.Stdin, c.Stderr, c.WaitDelay = in, &complaint, time.Second
	out, err := c.Output()
	text := strings.TrimSpace(string(out))
	var end *exec.ExitError
	switch why := strings.TrimSpace(complaint.String()); {
	case err == nil:
		return text, nil
	case ctx.Err() != nil:
		return text, ctx.Err()
	case errors.As(err, &end) && end.ExitCode() > 0 && end.ExitCode() != 255: // which is ssh's own
		return text, fmt.Errorf("%w: %.2000s", ErrFailed, strings.TrimPrefix(why, "tugg: "))
	case why != "":
		return text, errors.New(why)
	}
	return text, err
}

func (h *Host) program() string { return h.dir + "/program-" + h.sum[:16] }

// do has the Mac's part do something. It is brought there first if it is not there, or damaged.
func (h *Host) do(ctx context.Context, in io.Reader, words string) (string, error) {
	if err := h.ready(ctx); err != nil {
		return "", err
	}
	return h.run(ctx, in, h.command(words))
}

func (h *Host) command(words string) string {
	return fmt.Sprintf(`exec "%s/tugg-virtual" %s`, h.program(), words)
}

func (h *Host) ready(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.there {
		return nil
	}
	whole := func(at string) string {
		return fmt.Sprintf(`[ "$(cat "%[1]s/tugg-virtual" "%[1]s/guest" 2>/dev/null | shasum -a 256 | cut -c 1-64)" = %[2]s ]`, at, h.sum)
	}
	text, err := h.run(ctx, nil, whole(h.program())+` && echo there || echo missing`)
	if err != nil {
		return err
	}
	if text != "there" {
		var files bytes.Buffer
		w := tar.NewWriter(&files)
		for name, content := range h.files {
			err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o700, Size: int64(len(content)), Typeflag: tar.TypeReg})
			if err == nil {
				_, err = w.Write(content)
			}
			if err != nil {
				return err
			}
		}
		if err := w.Close(); err != nil {
			return err
		}
		// Only what has arrived completely gets its name. A machine that runs does not need the older ones.
		if _, err := h.run(ctx, &files, fmt.Sprintf(`umask 077; d="%s"; t="$d/.new-$$"; mkdir -p "$t" && tar -xf - -C "$t" && %s && rm -rf "$d"/program-* && mv "$t" "%s"`,
			h.dir, whole("$t"), h.program())); err != nil {
			return fmt.Errorf("bringing the program for virtual machines: %w", err)
		}
	}
	h.there = true
	return nil
}

// Missing says what has to be brought before a machine can start.
func (h *Host) Missing(ctx context.Context) ([]string, error) {
	text, err := h.do(ctx, nil, "missing "+disk)
	return strings.Fields(text), err
}

// Fetch has the Mac get the program that starts machines from its makers.
func (h *Host) Fetch(ctx context.Context) error {
	_, err := h.do(ctx, nil, "fetch")
	return err
}

// Put brings the disk.
func (h *Host) Put(ctx context.Context, from io.Reader) error {
	_, err := h.do(ctx, from, "put "+disk)
	return err
}

// Start starts a machine unless it runs, and returns when its Docker answers. It has so many processors, and
// takes memory from the Mac when it uses it, up to so many bytes. From then on it belongs to this turn, a word
// that nobody else uses.
func (h *Host) Start(ctx context.Context, number int, turn string, processors int, memory int64) error {
	// The Mac's part waits for the machine as long as its input is open, so that it does not go on for
	// somebody who has been killed.
	waits, waiting, err := os.Pipe()
	if err != nil {
		return err
	}
	defer waits.Close()
	defer waiting.Close()
	text, err := h.do(ctx, waits, fmt.Sprintf("start %d %s %s %d %d", number, turn, disk, processors, memory>>20))
	if err == nil && text != "" {
		return ErrLacking
	}
	return err
}

// Dial is the script whose input and output are a connection to the Docker of a machine that runs.
func (h *Host) Dial(number int) string { return h.command("dial " + strconv.Itoa(number)) }

// Use is the memory that a machine has taken from the Mac.
func (h *Host) Use(ctx context.Context, number int) (int64, error) {
	text, err := h.do(ctx, nil, "use "+strconv.Itoa(number))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(text, 10, 64)
}

// End ends a machine, whatever runs in it, unless somebody has started it for another turn. After that, the
// Mac has its memory back.
func (h *Host) End(ctx context.Context, number int, turn string) error {
	_, err := h.do(ctx, nil, fmt.Sprintf("end %d %s", number, turn))
	return err
}

// Running lists the machines that run, and whose turn it is.
func (h *Host) Running(ctx context.Context) (map[int]string, error) { return h.each(ctx, "running") }

// Sizes says what each machine takes on the disk of the Mac.
func (h *Host) Sizes(ctx context.Context) (map[int]int64, error) {
	texts, err := h.each(ctx, "sizes")
	if err != nil {
		return nil, err
	}
	all := map[int]int64{}
	for number, text := range texts {
		if all[number], err = strconv.ParseInt(text, 10, 64); err != nil {
			return nil, fmt.Errorf("asking for the sizes of the machines, the Mac answers %.200q", text)
		}
	}
	return all, nil
}

// each asks for something about each machine.
func (h *Host) each(ctx context.Context, what string) (map[int]string, error) {
	if there, err := h.used(ctx); err != nil || !there {
		return nil, err
	}
	text, err := h.do(ctx, nil, what)
	if err != nil {
		return nil, err
	}
	all := map[int]string{}
	for line := range strings.Lines(text) {
		number, about, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, err := strconv.Atoi(number)
		if err != nil || about == "" {
			return nil, fmt.Errorf("asking for the machines (%s), the Mac answers %.200q", what, text)
		}
		all[n] = about
	}
	return all, nil
}

// Delete deletes a machine that does not run, with its disk.
func (h *Host) Delete(ctx context.Context, number int) error {
	_, err := h.do(ctx, nil, "delete "+strconv.Itoa(number))
	return err
}

// Remove ends all machines and deletes everything that was brought.
func (h *Host) Remove(ctx context.Context) error {
	if there, err := h.used(ctx); err != nil || !there {
		return err
	}
	_, err := h.do(ctx, nil, "remove")
	return err
}

// used says whether anything was ever brought.
func (h *Host) used(ctx context.Context) (bool, error) {
	text, err := h.run(ctx, nil, fmt.Sprintf(`[ -d "%s" ] && echo there || echo nothing`, h.dir))
	return text == "there", err
}
