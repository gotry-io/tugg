package store

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"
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
