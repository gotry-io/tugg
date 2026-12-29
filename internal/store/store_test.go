package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte("text"))
	sum := hex.EncodeToString(h[:])
	if s.Has(sum, 4) {
		t.Error("it is there before it was put there")
	}
	if err := s.Put(sum, strings.NewReader("other")); err == nil || s.Has(sum, 5) {
		t.Errorf("wrong contents were kept: %v", err)
	}
	for range 2 {
		if err := s.Put(sum, strings.NewReader("text")); err != nil {
			t.Fatal(err)
		}
	}
	if !s.Has(sum, 4) || s.Has(sum, 3) {
		t.Error("the size is not compared")
	}
	r, err := s.Open(sum)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if b, err := io.ReadAll(r); err != nil || string(b) != "text" {
		t.Errorf("got %q, %v", b, err)
	}
	for _, bad := range []string{"", "x", "../../../etc/passwd", strings.ToUpper(sum)} {
		if _, err := s.Open(bad); err == nil || s.Has(bad, 4) || s.Put(bad, strings.NewReader("text")) == nil {
			t.Errorf("%q was accepted as a checksum", bad)
		}
	}
}

func TestList(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var sums []string
	old := time.Now().Add(-48 * time.Hour)
	for _, text := range []string{"one", "three"} {
		sum := sha256.Sum256([]byte(text))
		sums = append(sums, hex.EncodeToString(sum[:]))
		if err := errors.Join(s.Put(sums[len(sums)-1], strings.NewReader(text)), os.Chtimes(s.path(sums[len(sums)-1]), old, old)); err != nil {
			t.Fatal(err)
		}
	}
	left := filepath.Join(filepath.Dir(s.path(sums[0])), ".new-1")
	if err := errors.Join(os.WriteFile(left, nil, 0o600), os.Chtimes(left, old, old)); err != nil {
		t.Fatal(err)
	}
	if !s.Has(sums[0], 3) || s.Has(sums[1], 3) { // the other size is no use of it
		t.Error("it does not know what it has")
	}
	all, err := s.List()
	slices.SortFunc(all, func(a, b File) int { return a.Used.Compare(b.Used) })
	if err != nil || len(all) != 2 || all[0].Sum != sums[1] || all[0].Size != 5 || time.Since(all[0].Used) < 47*time.Hour || all[1].Sum != sums[0] || time.Since(all[1].Used) > time.Hour {
		t.Errorf("listed are %+v, %v", all, err)
	}
	if _, err := os.Stat(left); err == nil {
		t.Error("what was left unfinished stays")
	}
	if err := s.Delete(sums[0]); err != nil || s.Has(sums[0], 3) {
		t.Errorf("deleting: %v", err)
	}
}
