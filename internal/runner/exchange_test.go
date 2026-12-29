package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func places(t *testing.T) Places {
	t.Helper()
	d := t.TempDir()
	p := Places{Work: filepath.Join(d, "work"), Store: filepath.Join(d, "store"), Attempt: filepath.Join(d, "attempt")}
	for _, dir := range []string{p.Store, p.Attempt} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

type contents map[string]string // by path

func (c contents) step() Step {
	s := Step{Command: []string{"true"}, TimeLimit: time.Minute, LogLimit: 1 << 20}
	for name, text := range c {
		sum := sha256.Sum256([]byte(text))
		s.Files = append(s.Files, File{Path: name, Sum: hex.EncodeToString(sum[:]), Size: int64(len(text))})
	}
	slices.SortFunc(s.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return s
}

func (c contents) open(f File) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(c[f.Path])), nil
}

// deliver connects both sides. It returns how many contents were sent.
func deliver(p Places, s Step, again []string, open func(File) (io.ReadCloser, error)) (int, error) {
	here, there := net.Pipe()
	received := make(chan error, 1)
	go func() {
		err := Receive(p, there, there)
		there.Close()
		received <- err
	}()
	got, err := Deliver(here, s, again, open)
	here.Close()
	if other := <-received; other != nil {
		err = errors.Join(err, other)
	}
	if err == nil && (got.Free <= 0 || got.Disk < got.Free) {
		err = fmt.Errorf("the disk is said to have %d bytes, and %d are free", got.Disk, got.Free)
	}
	return got.Files, err
}

func TestDeliverSendsOnlyWhatIsMissing(t *testing.T) {
	p, c := places(t), contents{"a": "one", "b/c": "two", "b/same": "two", "empty": ""}
	if n, err := deliver(p, c.step(), nil, c.open); n != 3 || err != nil {
		t.Fatalf("the first time %d files were sent, %v; want 3", n, err)
	}
	if n, err := deliver(p, c.step(), nil, c.open); n != 0 || err != nil {
		t.Errorf("the second time %d files were sent, %v; want 0", n, err)
	}
	c["a"] = "three"
	if n, err := deliver(p, c.step(), nil, c.open); n != 1 || err != nil {
		t.Errorf("after a change %d files were sent, %v; want 1", n, err)
	}
	// Contents that are damaged are asked for by checksum, or noticed by their length.
	s := c.step()
	if n, err := deliver(p, s, []string{s.Files[0].Sum}, c.open); n != 1 || err != nil {
		t.Errorf("one file was asked for again, and %d were sent, %v", n, err)
	}
	if err := os.WriteFile(p.blob(s.Files[0].Sum), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := deliver(p, s, nil, c.open); n != 1 || err != nil {
		t.Errorf("one file had lost its contents, and %d were sent, %v", n, err)
	}
	if _, err := place(p, s.Files, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	for name, want := range c {
		if got, err := os.ReadFile(filepath.Join(p.Work, name)); err != nil || string(got) != want {
			t.Errorf("%s contains %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestDeliverRefusesWhatChangesMeanwhile(t *testing.T) {
	c := contents{"a": "one"}
	for name, now := range map[string]string{"shorter": "x", "other contents": "two"} {
		p := places(t)
		_, err := deliver(p, c.step(), nil, func(File) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(now)), nil })
		if err == nil {
			t.Errorf("%s: a file changed while it was sent, and nobody noticed", name)
		}
		if _, err := os.Stat(p.step()); err == nil {
			t.Errorf("%s: the step is there, and could be run", name)
		}
		if _, err := os.Stat(p.blob(c.step().Files[0].Sum)); err == nil {
			t.Errorf("%s: wrong contents are in the store", name)
		}
	}
}

func TestValidate(t *testing.T) {
	sum := strings.Repeat("0a", 32)
	for name, change := range map[string]func(*Step){
		"no command":        func(s *Step) { s.Command = nil },
		"no time limit":     func(s *Step) { s.TimeLimit = 0 },
		"no log limit":      func(s *Step) { s.LogLimit = 0 },
		"outside":           func(s *Step) { s.Files = []File{{Path: "../x", Sum: sum}} },
		"absolute":          func(s *Step) { s.Files = []File{{Path: "/etc/x", Sum: sum}} },
		"not clean":         func(s *Step) { s.Files = []File{{Path: "a//b", Sum: sum}} },
		"the project":       func(s *Step) { s.Files = []File{{Path: ".", Sum: sum}} },
		"twice":             func(s *Step) { s.Files = []File{{Path: "a", Sum: sum}, {Path: "a", Sum: sum}} },
		"no checksum":       func(s *Step) { s.Files = []File{{Path: "a"}} },
		"bad checksum":      func(s *Step) { s.Files = []File{{Path: "a", Sum: "../../" + sum[6:]}} },
		"negative size":     func(s *Step) { s.Files = []File{{Path: "a", Sum: sum, Size: -1}} },
		"output outside":    func(s *Step) { s.Outputs = []string{"../x"} },
		"output everywhere": func(s *Step) { s.Outputs = []string{"/**"} },
	} {
		s := contents{"a": "b"}.step()
		if err := s.Validate(); err != nil {
			t.Fatal(err)
		}
		if change(&s); s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPlace(t *testing.T) {
	p := places(t)
	// What the environment has under these names gives way.
	for _, dir := range []string{"was-dir/x", "links"} {
		if err := os.MkdirAll(filepath.Join(p.Work, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	for name, to := range map[string]string{"links/a": filepath.Join(outside, "a"), "dir": outside} {
		if err := os.Symlink(to, filepath.Join(p.Work, name)); err != nil {
			t.Fatal(err)
		}
	}
	c := contents{"was-dir": "file", "links/a": "text", "dir/b": "text", "ok": "ok"}
	s := c.step()
	if _, err := deliver(p, s, nil, c.open); err != nil {
		t.Fatal(err)
	}
	if damaged, err := place(p, s.Files, os.Getuid(), os.Getgid()); err != nil || damaged != nil {
		t.Fatal(damaged, err)
	}
	if there, err := os.ReadDir(outside); err != nil || len(there) > 0 {
		t.Errorf("files were written through links of the environment: %v, %v", there, err)
	}
	var times []time.Time
	for name, want := range c {
		got, err := os.ReadFile(filepath.Join(p.Work, name))
		if err != nil || string(got) != want {
			t.Errorf("%s contains %q, %v", name, got, err)
		}
		info, err := os.Lstat(filepath.Join(p.Work, name))
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, info.ModTime())
	}
	for _, at := range times {
		if !at.Equal(times[0]) || time.Since(at) > time.Minute {
			t.Errorf("the files have the times %v; all have to be the same, and now", times)
		}
	}

	// Contents that are wrong or gone are named, and not used.
	bySum := func(name string) string {
		return s.Files[slices.IndexFunc(s.Files, func(f File) bool { return f.Path == name })].Sum
	}
	if err := errors.Join(os.WriteFile(p.blob(bySum("ok")), []byte("ko"), 0o644), os.Remove(p.blob(bySum("was-dir")))); err != nil {
		t.Fatal(err)
	}
	want := []string{bySum("ok"), bySum("was-dir")}
	slices.Sort(want)
	if damaged, err := place(p, s.Files, os.Getuid(), os.Getgid()); err != nil || !slices.Equal(damaged, want) {
		t.Errorf("damaged are %v, %v; want %v", damaged, err, want)
	}
}

func TestCollect(t *testing.T) {
	p := places(t)
	for name, text := range map[string]string{"dist/a": "a", "dist/x/b": "b", "report": "a", ".git/index": "i", "other": "o"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(p.Work, name)), 0o755), os.WriteFile(filepath.Join(p.Work, name), []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Mkdir(filepath.Join(p.Store, "ab"), 0o755), os.WriteFile(filepath.Join(p.Store, "ab", "x"), nil, 0o600), os.Symlink(p.Store, filepath.Join(p.Work, "link"))); err != nil {
		t.Fatal(err)
	}
	everywhere := func(string) bool { return true }
	within := func(path string) bool { return !strings.HasSuffix(path, "/store/ab") }
	if files, _, err := collect(p, []string{"link/ab/*"}, everywhere); err != nil || len(files) != 1 {
		t.Errorf("behind a link that leads out, it kept %+v, %v", files, err)
	}
	if files, _, err := collect(p, []string{"link/ab/*"}, within); err == nil {
		t.Errorf("behind a link to what is not the step's, it kept %+v", files)
	}
	files, missing, err := collect(p, []string{"dist/**", "dist/a", "report", "nothing/*.x", "none"}, within)
	if err != nil || !slices.Equal(missing, []string{"nothing/*.x", "none"}) {
		t.Fatalf("missing are %v, %v", missing, err)
	}
	if all, _, err := collect(p, []string{"**"}, everywhere); err != nil || len(all) != 5 {
		t.Errorf("all files are %+v, %v; want 5, without those of Git", all, err)
	}
	if err := writeJSON(p.ending(), Ending{Outputs: files}); err != nil {
		t.Fatal(err)
	}
	var sent bytes.Buffer
	if err := Send(p, &sent); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	whole := sent.Bytes()
	report, err := Collect(bytes.NewReader(whole), func(f File, r io.Reader) error {
		b, err := io.ReadAll(r)
		got[f.Path] = string(b)
		return err
	})
	end := report.Ending
	if err != nil || len(end.Outputs) != 3 || got["dist/a"] != "a" || got["dist/x/b"] != "b" {
		t.Errorf("collected %v and %+v, %v", got, end, err)
	}
	ignore := func(_ File, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }
	if _, err := Collect(bytes.NewReader(whole[:len(whole)-1]), ignore); err == nil {
		t.Error("the last byte is missing, and nobody noticed")
	}
	whole[len(whole)-1]++
	if _, err := Collect(bytes.NewReader(whole), ignore); err == nil {
		t.Error("the last byte is wrong, and nobody noticed")
	}
}

// Without a record there is no ending, whatever else is there.
func TestSendWithoutARecord(t *testing.T) {
	p := places(t)
	if err := writeJSON(p.network(), Network{Packets: 1, First: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	var sent bytes.Buffer
	if err := Send(p, &sent); err != nil {
		t.Fatal(err)
	}
	report, err := Collect(&sent, nil)
	if report.Ending != nil || report.Network == nil || !report.Network.Used() || report.Delivered || err != nil {
		t.Errorf("got %+v, %v", report, err)
	}
	if err := os.WriteFile(p.ending(), []byte(`{"exit":0`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Send(p, &sent); err == nil {
		t.Error("half a record was sent")
	}
}
