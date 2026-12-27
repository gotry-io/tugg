package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/runner"
)

// breaking is a coordinator that is killed the first times it is asked for each thing: once
// before it has done anything, and once after it has begun to answer.
func breaking(t *testing.T, answer http.Handler, things ...string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tugg") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	asked := map[string]*atomic.Int32{}
	for _, thing := range things {
		asked[thing] = &atomic.Int32{}
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := asked[r.Method+" "+r.URL.Path]
		if n == nil || n.Load() == 2 {
			answer.ServeHTTP(w, r)
			return
		}
		if n.Add(1) == 2 {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"kind":`))
			_ = http.NewResponseController(w).Flush()
		}
		panic(http.ErrAbortHandler)
	})}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { server.Close(); os.RemoveAll(dir) })
	return l.Addr().String()
}

func TestACoordinatorThatIsKilled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("text"))
	file := runner.File{Path: "a", Sum: hex.EncodeToString(sum[:]), Size: 4}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+api.PathMissing, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]api.Content{{Sum: file.Sum, Size: file.Size}})
	})
	mux.HandleFunc("POST "+api.PathFiles, func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET "+api.PathFiles, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("text")) })
	mux.HandleFunc("POST "+api.PathTasks, func(w http.ResponseWriter, r *http.Request) {
		var request api.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Key == "" {
			t.Errorf("the request is %+v, %v", request, err)
		}
		_ = json.NewEncoder(w).Encode(api.Task{ID: 7})
	})
	mux.HandleFunc("GET "+api.PathTasks+"/7/events", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.Event{Kind: api.EventEnd, Task: &api.Task{State: api.Succeeded}})
	})
	away := 0
	c := New(breaking(t, mux, "POST "+api.PathMissing, "POST "+api.PathFiles, "GET "+api.PathFiles,
		"POST "+api.PathTasks, "GET "+api.PathTasks+"/7/events"), func() { away++ })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	task, err := c.Submit(ctx, root, api.Request{Step: runner.Step{Files: []runner.File{file}}})
	if err != nil || task.ID != 7 || away != 1 {
		t.Errorf("submitting: %+v, %v, told %d times", task, err, away)
	}
	if end, err := c.Watch(ctx, 7, func(api.Event) error { return nil }); err != nil || end.State != api.Succeeded {
		t.Errorf("watching: %+v, %v", end, err)
	}
	to := t.TempDir()
	if _, err := c.Fetch(ctx, to, []runner.File{file}, time.Now()); err != nil {
		t.Errorf("fetching: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(to, "a")); err != nil || string(b) != "text" {
		t.Errorf("fetched is %q, %v", b, err)
	}
}

// What is wrong here does not become right by waiting for the coordinator.
func TestWhatIsNotRepeated(t *testing.T) {
	t.Parallel()
	nobody := New(filepath.Join(t.TempDir(), "s"), func() { t.Error("it waits") })
	if _, err := nobody.Submit(t.Context(), "", api.Request{}); !errors.Is(err, ErrAway) {
		t.Errorf("without a coordinator: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+api.PathMissing, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"sum":"x","size":4}]`))
	})
	mux.HandleFunc("POST "+api.PathFiles, func(_ http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	c := New(breaking(t, mux), func() { t.Error("it waits") })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := c.Submit(ctx, t.TempDir(), api.Request{Step: runner.Step{Files: []runner.File{{Path: "gone", Sum: "x", Size: 4}}}})
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "gone") {
		t.Errorf("a file that is gone: %v", err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "saved"), []byte("now "), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = c.Submit(ctx, root, api.Request{Step: runner.Step{Files: []runner.File{{Path: "saved", Sum: "x", Size: 4}}}})
	if err == nil || !strings.Contains(err.Error(), "saved has changed") {
		t.Errorf("a file that was saved in between: %v", err)
	}
}
