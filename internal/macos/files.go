//go:build darwin && arm64

package macos

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Clone copies a file, or a directory with everything in it. The copy shares its disk with the
// original until one of the two is changed.
func Clone(from, to string) error {
	if err := unix.Clonefile(from, to, unix.CLONE_NOFOLLOW|unix.CLONE_NOOWNERCOPY); err != nil {
		return &os.LinkError{Op: "clone", Old: from, New: to, Err: err}
	}
	return nil
}

// Size is what a file or a directory takes on the disk, as far as this account sees it. What shares its disk with a
// copy counts in full.
func Size(path string) (all int64) {
	seen := map[uint64]bool{} // files with more than one name
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // it has just been removed, or is not for this account
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		file, ok := info.Sys().(*syscall.Stat_t)
		if !ok || seen[file.Ino] {
			return nil
		}
		if file.Nlink > 1 && !d.IsDir() {
			seen[file.Ino] = true
		}
		all += file.Blocks * 512
		return nil
	})
	return all
}

// Delete removes a file or a directory, also what somebody has protected from that.
func Delete(path string) error {
	err := os.RemoveAll(path)
	for range 2 { // a protection can hide another one
		if err == nil {
			return nil
		}
		unprotect(path)
		err = os.RemoveAll(path)
	}
	return err
}

// Flush returns when a file, and everything that was written before, is on the disk.
func Flush(path string) error {
	unix.Sync()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

const (
	immutable = unix.UF_IMMUTABLE | unix.UF_APPEND
	mutable   = "nouchg,nouappnd" // the names for the opposite
)

// unprotect allows its owner everything with a file or a directory, and with all in it.
func unprotect(path string) {
	_ = exec.Command("/bin/chmod", "-R", "-N", path).Run() // rules that forbid deleting
	_ = filepath.WalkDir(path, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.Type() == fs.ModeSymlink {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Sys().(*syscall.Stat_t).Flags&immutable != 0 {
			_ = unix.Chflags(name, 0)
		}
		if d.IsDir() {
			_ = os.Chmod(name, 0o700) // before it is read
		}
		return nil
	})
	_ = exec.Command("/usr/bin/find", path, "-type", "l", "-exec", "/usr/bin/chflags", "-h", mutable, "{}", "+",
		"-exec", "/bin/chmod", "-h", "-N", "{}", "+").Run()
}

// loosen takes away what a step can have set to forbid moving a file or a directory. The rules that
// macOS has for some directories stay, and so do those of a step for a directory.
func loosen(path string, isDir bool) {
	for _, one := range []string{filepath.Dir(path), path} {
		info, err := os.Lstat(one)
		if err != nil {
			continue
		}
		if info.Sys().(*syscall.Stat_t).Flags&immutable != 0 {
			_ = exec.Command("/usr/bin/chflags", "-h", mutable, one).Run()
		}
		if mode := info.Mode().Perm(); info.IsDir() && mode&0o700 != 0o700 {
			_ = os.Chmod(one, mode|0o700)
		}
		if !isDir {
			_ = exec.Command("/bin/chmod", "-h", "-N", one).Run()
		}
	}
}

// Open gives the home directory its usual rights. Without them tugg does not reach its own files
// there, and the SSH server lets nobody in.
func (a *Account) Open() error {
	loosen(a.Home, true)
	return os.Chmod(a.Home, 0o700)
}

// Reach goes to a directory below the home directory, so that it can be changed and moved. It makes
// what is missing on the way, if it may. A step can have left a link there, which leads to what steps
// must not touch, and nothing follows it.
func (a *Account) Reach(path string, add bool) error {
	below, err := filepath.Rel(a.Home, path)
	if err != nil || !filepath.IsLocal(below) {
		return fmt.Errorf("%s is not in %s", path, a.Home)
	}
	at := a.Home
	for name := range strings.SplitSeq(below, string(os.PathSeparator)) {
		at = filepath.Join(at, name)
		info, err := os.Lstat(at)
		if add && errors.Is(err, fs.ErrNotExist) {
			if err = os.Mkdir(at, 0o755); err == nil {
				continue
			}
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return &fs.PathError{Op: "reach", Path: at, Err: syscall.ENOTDIR}
		}
		if mode := info.Mode().Perm(); mode&0o700 != 0o700 {
			if err := os.Chmod(at, mode|0o700); err != nil {
				return err
			}
		}
	}
	return nil
}

// TakeOut moves everything in the home directory that is not tugg's into a directory, which can have
// a part of it already. A few directories, which macOS protects from being moved, stay there without
// their contents.
func (a *Account) TakeOut(to string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	return into(a.Home, to)
}

// PutIn moves everything in a directory into the home directory.
func (a *Account) PutIn(from string) error { return into(from, a.Home) }

// Empty deletes everything that a step could find of what was there before.
func (a *Account) Empty() error {
	entries, err := os.ReadDir(a.Home)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(a.Home, e.Name())
		if slices.Contains(kept, e.Name()) || slices.Contains(ofEveryone, e.Name()) && hollow(path) {
			continue
		}
		if err := Delete(path); err != nil {
			return err
		}
	}
	for _, dir := range a.Temporary {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			// Services of the system have files of their own here. They can be back at once, and some
			// cannot be deleted.
			_ = Delete(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// ofEveryone are the directories that macOS makes in each home directory. It protects them and some
// of those inside from being deleted.
var ofEveryone = []string{"Desktop", "Documents", "Downloads", "Library", "Movies", "Music", "Pictures", "Public"}

// hollow deletes what is in a directory, and says whether only empty directories are left.
func hollow(path string) bool {
	if os.RemoveAll(path) == nil {
		return true
	}
	return filepath.WalkDir(path, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			err = fs.ErrExist
		}
		return err
	}) == nil
}

func into(from, to string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	var problems []error
	for _, e := range entries {
		if !slices.Contains(kept, e.Name()) {
			problems = append(problems, Move(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())))
		}
	}
	return errors.Join(problems...)
}

// Move renames a file or a directory, also one that a step has protected from that. Where a
// directory cannot be renamed, because macOS protects it or there is one of this name already, its
// contents are.
func Move(from, to string) error {
	err := os.Rename(from, to)
	if err == nil {
		return nil
	}
	info, failed := os.Lstat(from)
	if errors.Is(failed, fs.ErrNotExist) { // a service has just deleted it
		return nil
	}
	if failed != nil {
		return errors.Join(err, failed)
	}
	if there, missing := os.Lstat(to); missing != nil || !there.IsDir() {
		loosen(from, info.IsDir()) // a directory has an entry for its parent, so it has to be writable as well
		if err = os.Rename(from, to); err == nil && info.IsDir() {
			return os.Chmod(to, info.Mode().Perm())
		}
	}
	if err == nil || !info.IsDir() {
		return err
	}
	if err := os.Mkdir(to, info.Mode().Perm()|0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := Move(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// A Lock is a file that only one process has at a time, until it ends in whichever way. Others can
// see which one that is. The process itself must not open the file a second time: closing that would
// give up the lock.
type Lock struct{ file *os.File }

// Unlock gives the file to the next one.
func (l Lock) Unlock() { l.file.Close() }

// Take locks a file, and waits until that is possible.
func Take(path string) (Lock, error) { return lock(path, unix.F_SETLKW) }

// TakeNow locks a file, unless another process has it.
func TakeNow(path string) (l Lock, ok bool, err error) {
	l, err = lock(path, unix.F_SETLK)
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
		return l, false, nil
	}
	return l, err == nil, err
}

func lock(path string, how int) (Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return Lock{}, err
	}
	for {
		err = unix.FcntlFlock(f.Fd(), how, &unix.Flock_t{Type: unix.F_WRLCK})
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return Lock{}, &fs.PathError{Op: "lock", Path: path, Err: err}
	}
	return Lock{f}, nil
}

// Holder is the process that has locked a file, 0 if there is none.
func Holder(path string) (pid int, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	asked := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &asked); err != nil {
		return 0, &fs.PathError{Op: "lock", Path: path, Err: err}
	}
	if asked.Type == unix.F_UNLCK {
		return 0, nil
	}
	return int(asked.Pid), nil
}
