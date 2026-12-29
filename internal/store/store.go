// Package store keeps the coordinator's files under their checksums.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// A Store is a directory.
type Store struct{ dir string }

var checksum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Open makes the directory if it is not there.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func (s *Store) path(sum string) string { return filepath.Join(s.dir, sum[:2], sum) }

// touchEvery is how exact the time is at which a file was used last.
const touchEvery = time.Hour

// Has says whether the contents are there, with the size they should have. That counts as using them.
func (s *Store) Has(sum string, size int64) bool {
	if !checksum.MatchString(sum) {
		return false
	}
	info, err := os.Stat(s.path(sum))
	if err != nil || info.Size() != size {
		return false
	}
	if now := time.Now(); now.Sub(info.ModTime()) > touchEvery {
		return os.Chtimes(s.path(sum), now, now) == nil // or it has just been deleted
	}
	return true
}

// A File is one of the contents.
type File struct {
	Sum  string
	Size int64
	Used time.Time
}

// List returns all of them, and deletes what a program that was killed has left unfinished.
func (s *Store) List() (all []File, err error) {
	err = filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return nil // it has just been given its name
		}
		if checksum.MatchString(d.Name()) {
			all = append(all, File{Sum: d.Name(), Size: info.Size(), Used: info.ModTime()})
		} else if time.Since(info.ModTime()) > 24*time.Hour {
			return os.Remove(path)
		}
		return nil
	})
	return all, err
}

// Delete deletes contents.
func (s *Store) Delete(sum string) error { return os.Remove(s.path(sum)) }

// Put reads contents to their end and keeps them if they have the checksum.
func (s *Store) Put(sum string, r io.Reader) error {
	if !checksum.MatchString(sum) {
		return fmt.Errorf("not a checksum: %.80q", sum)
	}
	dir := filepath.Dir(s.path(sum))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	w, err := os.CreateTemp(dir, ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(w.Name())
	defer w.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(w, h), r); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("the contents have the checksum %s instead of %s", got, sum)
	}
	if err := w.Close(); err != nil {
		return err
	}
	return os.Rename(w.Name(), s.path(sum))
}

// Open gives the contents. Who reads them checks them: a worker compares what arrives, and so
// does the command line.
func (s *Store) Open(sum string) (io.ReadCloser, error) {
	if !checksum.MatchString(sum) {
		return nil, errors.New("not a checksum")
	}
	return os.Open(s.path(sum))
}
