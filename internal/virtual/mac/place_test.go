//go:build darwin && arm64

package mac

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func place(t *testing.T) Place {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "me")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return Place{dir}
}

func packed(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for name, text := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(text)), Mode: 0o600, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestTheDisk(t *testing.T) {
	p := place(t)
	if got := p.Missing("new"); !slices.Equal(got, []string{"disk", "vfkit"}) {
		t.Errorf("%v is missing", got)
	}
	if err := os.WriteFile(p.at(vfkit), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	whole := packed(t, map[string]string{"kernel": "k", "disk": strings.Repeat("d", 1<<20)})
	// Half of one is none.
	for name, bad := range map[string][]byte{
		"half of it": whole[:len(whole)/2], "without its end": whole[:len(whole)-4], "out of its directory": packed(t, map[string]string{"../x": "x"}),
	} {
		if err := p.Put("new", bytes.NewReader(bad)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if left, err := os.ReadDir(p.dir); err != nil || len(left) != 1 || !slices.Equal(p.Missing("new"), []string{"disk"}) {
		t.Errorf("%v is left, %v", left, err)
	}
	if err := os.Mkdir(p.at("disk-old"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 { // two tasks can bring it at the same time
		if err := p.Put("new", bytes.NewReader(whole)); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(p.at("disk-new", "kernel")); err != nil || string(b) != "k" || len(p.Missing("new")) > 0 {
		t.Errorf("the kernel is %q, %v", b, err)
	}
	if text, err := exec.Command("/usr/bin/tmutil", "isexcluded", p.dir).CombinedOutput(); err != nil || !strings.Contains(string(text), "[Excluded]") {
		t.Errorf("for backups, it is %s, %v", text, err)
	}
	if left, err := os.ReadDir(p.dir); err != nil || len(left) != 2 {
		t.Errorf("%v is left, %v", left, err)
	}
}

func TestMachinesThatDoNotRun(t *testing.T) {
	p := place(t)
	one := p.Machine(1)
	if err := one.End(""); err != nil {
		t.Errorf("ending one that never was: %v", err)
	}
	if use, err := one.Use(); use != 0 || err != nil {
		t.Errorf("it uses %d, %v", use, err)
	}
	if err := one.Start("mine", "new", func() *exec.Cmd { t.Error("it was started"); return nil }, nil); err != ErrMissing {
		t.Errorf("without a disk: %v", err)
	}
	if err := one.Dial(strings.NewReader(""), new(bytes.Buffer)); err == nil {
		t.Error("something answers")
	}
	for _, name := range []string{"1", "2", "3"} {
		if err := errors.Join(os.MkdirAll(p.at(name), 0o700), os.WriteFile(p.at(name, "data"), make([]byte, 2<<20), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if all, err := p.Running(); len(all) > 0 || err != nil {
		t.Errorf("%v run, %v", all, err)
	}
	if sizes, err := p.Sizes(); len(sizes) != 3 || sizes[2] < 2<<20 || sizes[2] > 3<<20 || err != nil {
		t.Errorf("they take %v, %v", sizes, err)
	}
	runs, ok, err := p.Machine(1).take()
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := p.Machine(1).Delete(); err == nil {
		t.Error("one that runs is deleted")
	}
	if err := errors.Join(runs.Close(), p.Machine(2).Delete(), p.Machine(4).Delete()); err != nil {
		t.Errorf("deleting one, and one that is not there: %v", err)
	}
	if all, err := p.machines(); !slices.Equal(all, []int{1, 3}) || err != nil {
		t.Errorf("after deleting one, there are %v, %v", all, err)
	}
	if err := p.Remove(); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(p.dir); err == nil {
		t.Error("something is left")
	}
}

// Who asked for the end of a machine can have been killed, and the request arrive when somebody else has it.
func TestAnEndThatComesLate(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "tugg") // the path of a socket has to be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := Place{dir}
	one := p.Machine(1)
	if err := os.Mkdir(one.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, ok, err := one.take()
	if !ok || err != nil {
		t.Fatal(err)
	}
	r := &running{Machine: one, turn: "first", end: make(chan struct{})}
	defer r.close()
	if err := r.serve("control", r.obey); err != nil {
		t.Fatal(err)
	}
	started := func(turn string) error {
		return one.Start(turn, "new", func() *exec.Cmd { t.Error("one that runs was started"); return nil }, nil)
	}
	if err := started("second"); err != nil {
		t.Fatal(err)
	}
	if all, err := p.Running(); !maps.Equal(all, map[int]string{1: "second"}) || err != nil {
		t.Errorf("%v run, %v", all, err)
	}
	gone := make(chan struct{})
	close(gone)
	if err := one.Start("third", "new", nil, gone); err == nil {
		t.Error("it was started for somebody who is gone")
	}
	if err := one.End("first"); err != nil {
		t.Error(err)
	}
	select {
	case <-r.end:
		t.Fatal("the end that was meant for the first has ended it for the second")
	default:
	}
	ended := make(chan error, 1)
	go func() { ended <- one.End("second") }()
	<-r.end
	if answer, err := one.ask("start third"); answer != "" || err != nil {
		t.Errorf("one that ends answers %q, %v", answer, err)
	}
	if all, err := p.Running(); len(all) > 0 || err != nil {
		t.Errorf("%v run, %v", all, err)
	}
	select {
	case err := <-ended:
		t.Errorf("it is over before the machine has ended: %v", err)
	case <-time.After(5 * retry):
	}
	lock.Close()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
