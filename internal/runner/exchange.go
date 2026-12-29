package runner

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// The coordinator and the runner exchange lines of JSON, and contents whose sizes the lines
// before them name. Deliver talks to Receive, and Collect to Send.

// maxLine is the longest line either accepts: a list of about 400,000 files.
const maxLine = 64 << 20

type delivery struct {
	Step  Step     `json:"step"`
	Again []string `json:"again,omitempty"`
}

type wanted struct {
	Missing []string `json:"missing"`
}

type received struct {
	Program string `json:"program"`
	Free    int64  `json:"free"`
	Disk    int64  `json:"disk"`
}

// Delivered is what came of sending a step.
type Delivered struct {
	Program string // the place of the runner, for starting the step
	Files   int    // how many contents were sent
	Free    int64  // on the disk of the worker's files, for this account
	Disk    int64  // how large that is
}

// A Report is what a worker knows of an attempt.
type Report struct {
	Delivered bool     `json:"delivered"` // the step is there; if not, neither is anything else
	Ending    *Ending  `json:"ending"`    // nil if there is no record
	Network   *Network `json:"network"`   // nil if the command was not started; known without a record too
}

var checksum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Deliver sends a step to a worker: its description, and the contents the worker lacks, which
// open provides. The checksums in again are sent although the worker has them.
func Deliver(conn io.ReadWriter, step Step, again []string, open func(File) (io.ReadCloser, error)) (Delivered, error) {
	if err := step.Validate(); err != nil {
		return Delivered{}, err
	}
	in := bufio.NewReader(conn)
	if err := writeLine(conn, delivery{step, again}); err != nil {
		return Delivered{}, fmt.Errorf("sending the list of files: %w", err)
	}
	var want wanted
	if err := readLine(in, &want); err != nil {
		return Delivered{}, fmt.Errorf("asking which files are missing: %w", err)
	}
	bySum := map[string]File{}
	for _, f := range step.Files {
		bySum[f.Sum] = f
	}
	out := bufio.NewWriterSize(conn, 256<<10)
	for _, sum := range want.Missing {
		f, ok := bySum[sum]
		if !ok || f.Link != "" {
			return Delivered{}, fmt.Errorf("the worker asked for contents that are not in the list: %.64q", sum)
		}
		if err := copyFile(out, f, open); err != nil {
			return Delivered{}, fmt.Errorf("sending %s: %w", f.Path, err)
		}
	}
	if err := out.Flush(); err != nil {
		return Delivered{}, fmt.Errorf("sending files: %w", err)
	}
	var done received
	if err := readLine(in, &done); err != nil {
		return Delivered{}, fmt.Errorf("waiting until the files are stored: %w", err)
	}
	return Delivered{Program: done.Program, Files: len(want.Missing), Free: done.Free, Disk: done.Disk}, nil
}

func copyFile(w io.Writer, f File, open func(File) (io.ReadCloser, error)) error {
	r, err := open(f)
	if err != nil {
		return err
	}
	defer r.Close()
	n, err := io.CopyN(w, r, f.Size)
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("it has %d bytes instead of %d; it changed while it was sent", n, f.Size)
	}
	return err
}

// Receive is the runner's side of Deliver.
func Receive(p Places, conn io.Reader, out io.Writer) error {
	in := bufio.NewReaderSize(conn, 256<<10)
	var d delivery
	if err := readLine(in, &d); err != nil {
		return fmt.Errorf("reading the list of files: %w", err)
	}
	if err := d.Step.Validate(); err != nil {
		return err
	}
	again := map[string]bool{}
	for _, sum := range d.Again {
		again[sum] = true
	}
	want, sizes, seen := wanted{Missing: []string{}}, []int64{}, map[string]bool{}
	for _, f := range d.Step.Files {
		if f.Link != "" || seen[f.Sum] {
			continue
		}
		seen[f.Sum] = true
		if info, err := os.Stat(p.blob(f.Sum)); err != nil || info.Size() != f.Size || again[f.Sum] {
			want.Missing, sizes = append(want.Missing, f.Sum), append(sizes, f.Size)
		}
	}
	if err := writeLine(out, want); err != nil {
		return err
	}
	for i, sum := range want.Missing {
		if err := os.MkdirAll(filepath.Dir(p.blob(sum)), 0o755); err != nil {
			return err
		}
		got, n, err := keep(filepath.Dir(p.blob(sum)), io.LimitReader(in, sizes[i]), false)
		if err != nil {
			return fmt.Errorf("storing a file: %w", err)
		}
		if n != sizes[i] {
			return fmt.Errorf("storing a file: %w", io.ErrUnexpectedEOF)
		}
		if got != sum {
			return fmt.Errorf("a file arrived with the checksum %s instead of %s", got, sum)
		}
	}
	program, err := settle(p)
	if err != nil {
		return fmt.Errorf("putting the runner into the store: %w", err)
	}
	if err := writeJSON(p.step(), d.Step); err != nil {
		return err
	}
	free, disk, err := OnDisk(p.Store)
	if err != nil {
		return fmt.Errorf("looking at the disk: %w", err)
	}
	return writeLine(out, received{Program: program, Free: free, Disk: disk})
}

// keep stores contents in a directory under their checksum. It writes to a temporary file
// first, so that a checksum always names what was complete. Without durable, a power cut can
// still damage it, and whoever reads it has to check.
func keep(dir string, r io.Reader, durable bool) (sum string, size int64, err error) {
	w, err := os.CreateTemp(dir, ".new-")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(w.Name())
	defer w.Close()
	h := sha256.New()
	if size, err = io.Copy(io.MultiWriter(w, h), r); err != nil {
		return "", 0, err
	}
	if err := w.Chmod(0o644); err != nil {
		return "", 0, err
	}
	if durable {
		if err := w.Sync(); err != nil {
			return "", 0, err
		}
	}
	if err := w.Close(); err != nil {
		return "", 0, err
	}
	sum = hex.EncodeToString(h.Sum(nil))
	return sum, size, os.Rename(w.Name(), filepath.Join(dir, sum))
}

// settle copies the running program into the store, from where every image can start it.
func settle(p Places) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	path := filepath.Join(p.Store, "runner-"+hex.EncodeToString(sum[:8]))
	if info, err := os.Stat(path); err == nil && info.Size() == int64(len(b)) {
		return path, nil
	}
	return path, replace(path, b, 0o755)
}

// Send is the runner's side of Collect.
func Send(p Places, out io.Writer) error {
	var c Report
	if _, err := os.Stat(p.step()); err == nil {
		c.Delivered = true
	}
	if err := readJSON(p.ending(), &c.Ending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading the record of the ending: %w", err)
	}
	if err := readJSON(p.network(), &c.Network); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading the note about the network: %w", err)
	}
	if err := writeLine(out, c); err != nil || c.Ending == nil {
		return err
	}
	sent := map[string]bool{}
	for _, f := range c.Ending.Outputs {
		if f.Link != "" || sent[f.Sum] {
			continue
		}
		sent[f.Sum] = true
		if err := copyFile(out, f, func(f File) (io.ReadCloser, error) {
			return os.Open(filepath.Join(p.outputs(), f.Sum))
		}); err != nil {
			return fmt.Errorf("sending %s: %w", f.Path, err)
		}
	}
	return nil
}

// Collect gets what is known of an attempt, and passes the contents of its outputs to store.
func Collect(conn io.Reader, store func(File, io.Reader) error) (Report, error) {
	in := bufio.NewReaderSize(conn, 256<<10)
	var c Report
	if err := readLine(in, &c); err != nil {
		return Report{}, fmt.Errorf("reading the record of the ending: %w", err)
	}
	if c.Ending == nil {
		return c, nil
	}
	seen := map[string]bool{}
	for _, f := range c.Ending.Outputs {
		if f.Link != "" || seen[f.Sum] {
			continue
		}
		seen[f.Sum] = true
		if !checksum.MatchString(f.Sum) || f.Size < 0 {
			return Report{}, fmt.Errorf("the output %s has no valid checksum or size", f.Path)
		}
		h := sha256.New()
		r := io.TeeReader(io.LimitReader(in, f.Size), h)
		if err := store(f, r); err != nil {
			return Report{}, fmt.Errorf("storing the output %s: %w", f.Path, err)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != f.Sum {
			return Report{}, fmt.Errorf("the output %s did not arrive complete", f.Path)
		}
	}
	return c, nil
}

func writeLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) >= maxLine {
		return fmt.Errorf("a list of %d bytes is too long", len(b))
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

func readLine(r *bufio.Reader, v any) error {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxLine {
			return errors.New("the line is too long")
		}
		line = append(line, part...)
		if err == nil {
			return json.Unmarshal(line, v)
		}
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return replace(path, b, 0o644)
}

// replace writes a file so that after a power cut it is there completely or not at all.
func replace(path string, b []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	w, err := os.CreateTemp(dir, ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(w.Name())
	defer w.Close()
	if _, err := w.Write(b); err != nil {
		return err
	}
	if err := w.Chmod(mode); err != nil {
		return err
	}
	if err := w.Sync(); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	if err := os.Rename(w.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
