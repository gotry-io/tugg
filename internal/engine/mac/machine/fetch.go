//go:build darwin && arm64

package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotry-io/tugg/internal/engine/mac/site"
)

const (
	pieceSize  = 64 << 20
	atOnce     = 8                // pieces. Apple's servers give each connection a part of what the line can do
	silence    = 30 * time.Second // after which a piece is asked for again
	fetchTries = 20               // for a piece, without getting any further
	fetchPause = 2 * time.Second
	sizeTries  = 5
)

// A fetching is a file that comes in pieces, side by side, and what is known of it in case it breaks off.
type fetching struct {
	URL  string `json:"url"`
	Size int64  `json:"size"`
	Done []int  `json:"done"` // the pieces that are on the disk

	mu    sync.Mutex
	file  *os.File
	state string // where this is written down
}

// sizeOf finds out how long a file is.
func sizeOf(ctx context.Context, url string) (size int64, err error) {
	for try := 1; ; try++ {
		size, err = askSize(ctx, url)
		if err == nil || try == sizeTries || errors.As(err, new(refused)) {
			return size, err
		}
		select {
		case <-time.After(fetchPause):
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		}
	}
}

// askSize asks for the first byte, which also shows that the server gives a file in pieces. Not every server says so
// when it is only asked about the file.
func askSize(ctx context.Context, url string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, silence)
	defer cancel()
	ask, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	ask.Header.Set("Range", "bytes=0-0")
	answer, err := http.DefaultClient.Do(ask)
	if err != nil {
		return 0, err
	}
	answer.Body.Close()
	part := answer.Header.Get("Content-Range")
	whole, ok := strings.CutPrefix(part, "bytes 0-0/")
	size, err := strconv.ParseInt(whole, 10, 64)
	switch {
	case passes(answer.StatusCode):
		return 0, fmt.Errorf("%s answers %s", url, answer.Status)
	case answer.StatusCode != http.StatusPartialContent || !ok || err != nil || size <= 0:
		return 0, refused{fmt.Errorf("%s answers %s with %q, and not with a part", url, answer.Status, part)}
	}
	return size, nil
}

// fetch gets a file. If it broke off before, only what is missing comes. It has its name when it is complete.
func fetch(ctx context.Context, url, to string, size int64, progress func(done int64)) error {
	part := to + ".part"
	f := &fetching{state: part + ".json"}
	if err := site.IgnoreMissing(site.ReadJSON(f.state, f)); err != nil || f.URL != url || f.Size != size || !site.Exists(part) {
		if err := errors.Join(site.IgnoreMissing(os.Remove(part)), site.IgnoreMissing(os.Remove(f.state))); err != nil {
			return err
		}
		f.URL, f.Size, f.Done = url, size, nil
	}
	var err error
	if f.file, err = os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return err
	}
	defer f.file.Close()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	todo := make(chan int)
	var all sync.WaitGroup
	for range atOnce {
		all.Go(func() {
			for n := range todo {
				if err := f.piece(ctx, n, progress); err != nil {
					cancel(err)
				}
			}
		})
	}
	f.mu.Lock()
	done := slices.Clone(f.Done)
	f.mu.Unlock()
	for n := range int((size + pieceSize - 1) / pieceSize) {
		if slices.Contains(done, n) {
			continue
		}
		select {
		case todo <- n:
		case <-ctx.Done():
		}
	}
	close(todo)
	all.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return errors.Join(f.file.Sync(), os.Rename(part, to), os.Remove(f.state))
}

// piece gets one, and begins again where it broke off.
func (f *fetching) piece(ctx context.Context, n int, progress func(done int64)) error {
	at := int64(n) * pieceSize
	end := min(at+pieceSize, f.Size)
	for tries := 0; at < end; tries++ {
		if tries == fetchTries {
			return fmt.Errorf("%s does not come any further", filepath.Base(f.URL))
		}
		if tries > 0 {
			select {
			case <-time.After(fetchPause):
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		got, err := f.some(ctx, at, end)
		if at += got; got > 0 {
			tries = 0
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if wrong := (refused{}); errors.As(err, &wrong) {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.file.Sync(); err != nil {
		return err
	}
	f.Done = append(f.Done, n)
	progress(min(int64(len(f.Done))*pieceSize, f.Size))
	return writeJSON(f.state, f)
}

// refused is an answer that does not change by asking again.
type refused struct{ error }

// passes says whether an answer can be another one soon. Many servers have Apple's files, and now and then one of
// them forbids what the next one gives.
func passes(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests || status == http.StatusForbidden
}

// some gets as much of a piece as one connection gives.
func (f *fetching) some(ctx context.Context, from, end int64) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	quiet := time.AfterFunc(silence, cancel)
	defer quiet.Stop()
	ask, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return 0, err
	}
	ask.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, end-1))
	answer, err := http.DefaultClient.Do(ask)
	if err != nil {
		return 0, err
	}
	defer answer.Body.Close()
	want := fmt.Sprintf("bytes %d-%d/%d", from, end-1, f.Size)
	switch {
	case passes(answer.StatusCode):
		return 0, fmt.Errorf("%s answers %s", f.URL, answer.Status)
	case answer.StatusCode != http.StatusPartialContent || answer.Header.Get("Content-Range") != want:
		return 0, refused{fmt.Errorf("%s answers %s with %q, and not with %q", f.URL, answer.Status, answer.Header.Get("Content-Range"), want)}
	}
	return io.Copy(io.NewOffsetWriter(f.file, from), watched{io.LimitReader(answer.Body, end-from), quiet})
}

// watched gives a reader more time whenever something has come.
type watched struct {
	io.Reader
	quiet *time.Timer
}

func (w watched) Read(b []byte) (int, error) {
	n, err := w.Reader.Read(b)
	if n > 0 {
		w.quiet.Reset(silence)
	}
	return n, err
}
