package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/pattern"
)

// place puts a step's files into Work, for the account that runs the command. It returns the
// checksums whose contents in the store are missing or wrong.
//
// All files get the same time, the present. They are newer than everything in the environment,
// so no cache takes an old result for the present one, and none is newer than another, so make
// does not rebuild a file of the project because another one happened to be written after it.
func place(p Places, files []File, uid, gid int) (damaged []string, err error) {
	if err := os.MkdirAll(p.Work, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(p.Work)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := os.Chown(p.Work, uid, gid); err != nil {
		return nil, err
	}
	made := map[string]bool{".": true}
	for _, f := range files {
		if err := makeDir(root, path.Dir(f.Path), uid, gid, made); err != nil {
			return nil, err
		}
	}
	now := time.Now()
	var mu sync.Mutex
	var problems []error
	todo := make(chan File)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for f := range todo {
				ok, err := placeFile(p, root, f, uid, gid, now)
				mu.Lock()
				if err != nil {
					problems = append(problems, fmt.Errorf("%s: %w", f.Path, err))
				} else if !ok {
					damaged = append(damaged, f.Sum)
				}
				mu.Unlock()
			}
		})
	}
	for _, f := range files {
		todo <- f
	}
	close(todo)
	workers.Wait()
	slices.Sort(damaged)
	return slices.Compact(damaged), errors.Join(problems[:min(len(problems), 5)]...)
}

func makeDir(root *os.Root, dir string, uid, gid int, made map[string]bool) error {
	if made[dir] {
		return nil
	}
	if err := makeDir(root, path.Dir(dir), uid, gid, made); err != nil {
		return err
	}
	made[dir] = true
	switch info, err := root.Lstat(dir); {
	case err == nil && info.IsDir():
		return nil
	case err == nil:
		// The environment has something else of this name. The project's files count.
		if err := root.Remove(dir); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := root.Mkdir(dir, 0o755); err != nil {
		return err
	}
	return root.Lchown(dir, uid, gid)
}

func placeFile(p Places, root *os.Root, f File, uid, gid int, now time.Time) (ok bool, err error) {
	if err := root.RemoveAll(f.Path); err != nil {
		return false, err
	}
	if f.Link != "" {
		if err := root.Symlink(f.Link, f.Path); err != nil {
			return false, err
		}
		return true, root.Lchown(f.Path, uid, gid)
	}
	r, err := os.Open(p.blob(f.Sum))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer r.Close()
	mode := os.FileMode(0o644)
	if f.Exec {
		mode = 0o755
	}
	w, err := root.OpenFile(f.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return false, err
	}
	defer w.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(w, h), r); err != nil {
		return false, err
	}
	if hex.EncodeToString(h.Sum(nil)) != f.Sum {
		return false, nil
	}
	if err := errors.Join(w.Chown(uid, gid), w.Close()); err != nil {
		return false, err
	}
	return true, root.Chtimes(f.Path, now, now)
}

// collect keeps the files that fit the patterns, and names the patterns that nothing fits. A link can
// lead to a directory outside the project, if all in it is the step's.
func collect(p Places, patterns []string, reaches func(path string) bool) (files []File, missing []string, err error) {
	if len(patterns) == 0 {
		return nil, nil, nil
	}
	if err := os.MkdirAll(p.outputs(), 0o755); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, one := range patterns {
		found := false
		from := filepath.Join(p.Work, pattern.Base(one))
		behind, err := filepath.EvalSymlinks(filepath.Dir(from)) // the last part can be a link, which is not followed
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, one)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		behind = filepath.Join(behind, filepath.Base(from))
		err = filepath.WalkDir(from, func(name string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if at := behind + strings.TrimPrefix(name, from); !reaches(at) {
				return fmt.Errorf("%s fits files in %s, which are not the step's", one, at)
			}
			rel, err := filepath.Rel(p.Work, name)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() && rel == ".git" {
				return filepath.SkipDir
			}
			if d.IsDir() || !d.Type().IsRegular() && d.Type() != fs.ModeSymlink || !pattern.Match(one, rel) {
				return nil
			}
			found = true
			if seen[rel] {
				return nil
			}
			seen[rel] = true
			f, err := keepOutput(p, name, rel, d)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			files = append(files, f)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		if !found {
			missing = append(missing, one)
		}
	}
	return files, missing, nil
}

func keepOutput(p Places, name, rel string, d fs.DirEntry) (File, error) {
	if d.Type() == fs.ModeSymlink {
		to, err := os.Readlink(name)
		return File{Path: rel, Link: to}, err
	}
	r, err := os.Open(name)
	if err != nil {
		return File{}, err
	}
	defer r.Close()
	info, err := r.Stat()
	if err != nil {
		return File{}, err
	}
	// The record of the ending is on disk before the step counts as done, so what it names
	// has to be as well.
	sum, size, err := keep(p.outputs(), r, true)
	return File{Path: rel, Sum: sum, Size: size, Exec: info.Mode()&0o100 != 0}, err
}
