package docker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
)

// pretend is an engine whose Docker gives the answers of a test.
func pretend(t *testing.T, mux *http.ServeMux, logins Logins) *Engine {
	t.Helper()
	mux.HandleFunc("/_ping", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Api-Version", "1.52") })
	dir, err := os.MkdirTemp("", "tugg") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	e, err := New("test", Socket(l.Addr().String()), logins)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

// The outputs of a command are written down side by side, so times in a log can go back a
// little. The log here breaks after every entry once.
func TestFollowWithTimesOutOfOrder(t *testing.T) {
	const begin = 1_800_000_000
	seconds := []int64{0, 0, 0, 1, 1, 0, 1, 2, 70, 69, 70, 70, 69, 71, 71, 71, 200, 199, 200, 180, 200, 201, 200, 260, 261, 260}
	const running = 2 // how often the container is still running when it is asked about

	asked := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{version}/containers/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
		asked++
		status := "running"
		if asked > running {
			status = "exited"
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"Id":"x","State":{"Status":%q}}`, status)
	})
	mux.HandleFunc("GET /{version}/containers/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		for i, s := range seconds {
			if begin+s < since {
				continue
			}
			line := fmt.Sprintf("%s entry %d\n", time.Unix(begin+s, 5).UTC().Format("2006-01-02T15:04:05.000000000Z07:00"), i)
			head := []byte{byte(1 + i%2), 0, 0, 0, 0, 0, 0, 0}
			binary.BigEndian.PutUint32(head[4:], uint32(len(line)))
			w.Write(append(head, line...))
		}
	})
	e := pretend(t, mux, nobody)

	var want []string
	for i := range seconds {
		want = append(want, fmt.Sprintf("entry %d %v", i, i%2 == 1))
	}
	for every := 1; every <= len(seconds); every++ {
		var got []string
		var at engine.Position
		broken := errors.New("broken")
		asked = 0
		for {
			n := 0
			err := e.Follow(t.Context(), "x", at, func(entry engine.Entry) error {
				got = append(got, fmt.Sprintf("%s %v", strings.TrimSpace(string(entry.Text)), entry.Error))
				at = entry.After
				if n++; n == every {
					return broken
				}
				return nil
			})
			if err == nil {
				break
			}
			if !errors.Is(err, broken) {
				t.Fatal(err)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("with a break after every %d entries the log is\n%s", every, strings.Join(got, "\n"))
		}
	}
	for _, bad := range []engine.Position{"x", "1", "1:x", "-1:2", "1:-2", ":"} {
		if err := e.Follow(t.Context(), "x", bad, func(engine.Entry) error { return nil }); err == nil {
			t.Errorf("%q was accepted as a position", bad)
		}
	}
}
