//go:build darwin && arm64

package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFetch(t *testing.T) {
	content := make([]byte, 2*pieceSize+pieceSize/2) // so that each piece is more than what breaks off below
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(content)
	var mu sync.Mutex
	broken, stop, served := 0, false, int64(0)
	hold := fmt.Sprintf("bytes=%d-", 2*pieceSize) // the last piece does not come before the end of the first try
	forbidden := map[string]bool{}                // what was asked for once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		breaks := broken < 2 && r.Header.Get("Range") != "bytes=0-0"
		if breaks {
			broken++
		}
		refuse, asked := stop, r.Header.Get("Range")
		held := hold != "" && strings.HasPrefix(asked, hold)
		forbid := !forbidden[asked] && strings.HasPrefix(asked, "bytes=0-")
		forbidden[asked] = true
		mu.Unlock()
		if held {
			<-r.Context().Done()
			return
		}
		if refuse {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		if forbid { // as one of the many servers does that have Apple's files, now and then
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if breaks { // after a part of it
			w = &breaking{ResponseWriter: w, left: 1 << 20}
		}
		c := &counting{ResponseWriter: w}
		defer func() { mu.Lock(); served += c.n; mu.Unlock() }()
		http.ServeContent(c, r, "", time.Time{}, bytes.NewReader(content))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	size, err := sizeOf(ctx, server.URL)
	if err != nil || size != int64(len(content)) {
		t.Fatal(size, err)
	}
	to := filepath.Join(t.TempDir(), "file")

	// It ends in the middle, as when somebody closes the laptop.
	one, end := context.WithCancelCause(ctx)
	why := errors.New("closed")
	if err := fetch(one, server.URL, to, size, func(int64) { end(why) }); !errors.Is(err, why) {
		t.Errorf("it was ended, and says %v", err)
	}
	if _, err := os.Stat(to); err == nil {
		t.Error("a file that is not complete has its name")
	}
	mu.Lock()
	stop, hold = true, ""
	mu.Unlock()
	if err := fetch(ctx, server.URL, to, size, func(int64) {}); err == nil {
		t.Error("the server does not have it any more, and nobody noticed")
	}
	mu.Lock()
	stop, served = false, 0
	mu.Unlock()
	last := int64(0)
	if err := fetch(ctx, server.URL, to, size, func(done int64) { last = done }); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(to); err != nil || !bytes.Equal(got, content) {
		t.Errorf("another file has come, %v", err)
	}
	if last != size || served >= size {
		t.Errorf("in the end it says %d of %d, and %d bytes came again", last, size, served)
	}
	if left, _ := filepath.Glob(to + ".*"); len(left) > 0 {
		t.Errorf("left are %q", left)
	}
}

type counting struct {
	http.ResponseWriter
	n int64
}

func (c *counting) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

type breaking struct {
	http.ResponseWriter
	left int
}

func (b *breaking) Write(p []byte) (int, error) {
	if b.left -= len(p); b.left < 0 {
		panic(http.ErrAbortHandler)
	}
	return b.ResponseWriter.Write(p)
}
