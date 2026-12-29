//go:build darwin && arm64

package macos

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// home is a directory with what steps and macOS leave in one, and how they protect it.
func home(t *testing.T) *Account {
	t.Helper()
	a := &Account{Home: filepath.Join(t.TempDir(), "home"), Temporary: []string{t.TempDir()}}
	t.Cleanup(func() { _ = Delete(a.Home) })
	c := exec.Command("/bin/sh", "-ec", `
mkdir -p "$1" && cd "$1"
rule="everyone deny delete,delete_child"
mkdir -p .tugg .ssh Library/Preferences plain ro/deep flagged/deep ruled closed
for d in .tugg .ssh Library/Preferences plain ro/deep flagged/deep ruled closed; do echo "$d" > $d/x; done
echo file > ruled-file; echo file > flagged-file
ln -s nowhere ruled/link; ln -s nowhere flagged/link; ln -s nowhere flagged-link
chmod -h +a "$rule" ruled/link ruled/x ruled ruled-file
chmod +a "everyone deny delete" Library Library/Preferences
chflags -h uchg flagged/link flagged-link flagged/deep/x flagged/deep flagged flagged-file
chmod -R a-w ro
chmod 0 closed`, "sh", a.Home)
	if text, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return a
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	if err := filepath.WalkDir(dir, func(name string, _ fs.DirEntry, err error) error {
		if name != dir {
			found = append(found, name[len(dir)+1:])
		}
		return err
	}); err != nil {
		t.Error(err)
	}
	slices.Sort(found)
	return found
}

var stays = []string{".ssh", ".ssh/x", ".tugg", ".tugg/x", "Library", "Library/Preferences"}

func TestAProtectedHome(t *testing.T) {
	t.Run("deleted", func(t *testing.T) {
		a := home(t)
		if err := a.Empty(); err != nil {
			t.Error(err)
		}
		if left := names(t, a.Home); !slices.Equal(left, stays) {
			t.Errorf("these are left: %q", left)
		}
	})
	t.Run("moved", func(t *testing.T) {
		a := home(t)
		to := filepath.Join(a.Home, ".tugg", "left")
		if err := a.TakeOut(to); err != nil {
			t.Error(err)
		}
		if info, err := os.Lstat(filepath.Join(to, "closed")); err != nil || info.Mode().Perm() != 0 {
			t.Errorf("a directory has other rights now: %v, %v", info, err)
		}
		if err := os.Chmod(filepath.Join(to, "closed"), 0o700); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"Library", "Library/Preferences", "Library/Preferences/x", "closed", "closed/x", "flagged", "flagged-file", "flagged-link",
			"flagged/deep", "flagged/deep/x", "flagged/link", "plain", "plain/x", "ro", "ro/deep", "ro/deep/x", "ruled", "ruled-file", "ruled/link", "ruled/x",
		}
		if got := names(t, to); !slices.Equal(got, want) {
			t.Errorf("these were moved: %q", got)
		}
		if err := Delete(to); err != nil {
			t.Error(err)
		}
		if err := a.Empty(); err != nil {
			t.Error(err)
		}
		if left := names(t, a.Home); !slices.Equal(left, stays) {
			t.Errorf("these are left: %q", left)
		}
	})
	t.Run("without its rights", func(t *testing.T) {
		a := home(t)
		if text, err := exec.Command("/bin/sh", "-ec", `chmod 0 "$1"; chflags uchg "$1"`, "sh", a.Home).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, text)
		}
		if err := a.Open(); err != nil {
			t.Error(err)
		}
		if err := a.Empty(); err != nil {
			t.Error(err)
		}
	})
}

// What a step has left can lead to places that are none of its business.
func TestReach(t *testing.T) {
	a := &Account{Home: t.TempDir()}
	other := t.TempDir()
	if err := errors.Join(os.Symlink(other, filepath.Join(a.Home, "link")), os.Mkdir(filepath.Join(a.Home, "closed"), 0), os.WriteFile(filepath.Join(a.Home, "file"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]struct{ there, added bool }{
		"new/deep":    {false, true},
		"closed":      {true, true},
		"closed/deep": {false, true},
		"link":        {false, false},
		"link/deep":   {false, false},
		"file/deep":   {false, false},
		"../deep":     {false, false},
	} {
		path = filepath.Join(a.Home, path)
		if err := a.Reach(path, false); (err == nil) != want.there {
			t.Errorf("%s: %v", path, err)
		}
		if err := a.Reach(path, true); (err == nil) != want.added {
			t.Errorf("%s, with what is missing: %v", path, err)
		}
	}
	if found := names(t, other); len(found) > 0 {
		t.Errorf("behind the link, it made %q", found)
	}
}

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
}
