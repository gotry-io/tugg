package runner

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// What takes no space does not count, and a file with two names counts once.
func TestSize(t *testing.T) {
	dir := t.TempDir()
	file, empty := filepath.Join(dir, "a", "file"), filepath.Join(dir, "empty")
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "a"), 0o700), os.WriteFile(file, bytes.Repeat([]byte("x"), 3<<20), 0o600), os.Link(file, filepath.Join(dir, "same")),
		os.WriteFile(empty, nil, 0o600), os.Truncate(empty, 1<<30), os.Symlink(file, filepath.Join(dir, "link"))); err != nil {
		t.Fatal(err)
	}
	if got := Size(dir); got < 3<<20 || got > 4<<20 {
		t.Errorf("3 MB are said to take %d bytes", got)
	}
	if got := Size(filepath.Join(dir, "nothing")); got != 0 {
		t.Errorf("nothing is said to take %d bytes", got)
	}
	var text bytes.Buffer
	if err := Weigh([]string{dir, filepath.Join(dir, "nothing")}, &text); err != nil || !regexp.MustCompile(`^3[0-9]{6}\n0\n$`).MatchString(text.String()) {
		t.Errorf("they are said to take %q, %v", text.String(), err)
	}
}
