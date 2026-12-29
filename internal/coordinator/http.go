package coordinator

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/ledger"
)

const (
	maxRequest = 64 << 20 // a task of about 400,000 files
	maxLine    = 4 << 10
	listed     = 20 // tasks
)

// Handler answers the command line.
func (c *Coordinator) Handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, answer func(http.ResponseWriter, *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			v, err := answer(w, r)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, ledger.ErrUnknown) {
					status = http.StatusNotFound
				}
				w.WriteHeader(status)
				v = api.Failure{Error: err.Error(), Asks: errors.As(err, new(api.Asks))}
			}
			_ = json.NewEncoder(w).Encode(v) // who asked has gone, if this fails
		})
	}
	handle("POST "+api.PathMissing, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var asked []api.Content
		if err := read(w, r, &asked); err != nil {
			return nil, err
		}
		missing := []api.Content{}
		for _, one := range asked {
			if !c.store.Has(one.Sum, one.Size) {
				missing = append(missing, one)
			}
		}
		return missing, nil
	})
	handle("POST "+api.PathFiles, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return struct{}{}, c.receive(r.Body)
	})
	mux.HandleFunc("GET "+api.PathFiles, func(w http.ResponseWriter, r *http.Request) {
		f, err := c.store.Open(r.URL.Query().Get("sum"))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(api.Failure{Error: "the files were deleted to make room for newer ones"})
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.Copy(w, f) // the receiver compares the checksum
	})
	handle("POST "+api.PathTasks, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var request api.Request
		if err := read(w, r, &request); err != nil {
			return nil, err
		}
		return c.Submit(request)
	})
	handle("GET "+api.PathTasks, func(http.ResponseWriter, *http.Request) (any, error) { return c.ledger.Tasks(listed) })
	handle("GET "+api.PathTasks+"/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id, err := number(r)
		if err != nil {
			return nil, err
		}
		return c.ledger.Task(id)
	})
	handle("POST "+api.PathTasks+"/{id}/cancel", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id, err := number(r)
		if err != nil {
			return nil, err
		}
		return struct{}{}, c.Cancel(id)
	})
	mux.HandleFunc("GET "+api.PathTasks+"/{id}/events", c.events)
	handle("GET "+api.PathWorkers, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		_, _ = c.configure() // what is wrong with that is asked for separately
		return c.Workers(r.Context(), r.URL.Query().Has("now")), nil
	})
	handle("POST "+api.PathWorkers, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var worker api.NewWorker
		if err := read(w, r, &worker); err != nil {
			return nil, err
		}
		return c.AddWorker(r.Context(), worker)
	})
	handle("DELETE "+api.PathWorkers, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return struct{}{}, c.RemoveWorker(r.Context(), r.URL.Query().Get("name"), r.URL.Query().Has("lost"))
	})
	handle("GET "+api.PathConfig, func(http.ResponseWriter, *http.Request) (any, error) {
		problem := c.configProblem()
		kept, may := c.ownDisk()
		return api.Config{Problem: problem, Kept: kept, MayKeep: may}, nil
	})
	return mux
}

func read(w http.ResponseWriter, r *http.Request, v any) error {
	in := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
	in.DisallowUnknownFields()
	if err := in.Decode(v); err != nil {
		return fmt.Errorf("the request cannot be read: %w", err)
	}
	return nil
}

func number(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not the number of a task", r.PathValue("id"))
	}
	return id, nil
}

// receive stores files that follow each other: a line that names the contents, then those.
func (c *Coordinator) receive(body io.Reader) error {
	in := bufio.NewReaderSize(body, 256<<10)
	for {
		line, err := in.ReadSlice('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if err != nil || len(line) > maxLine {
			return errors.New("the files did not arrive complete")
		}
		var one api.Content
		if err := json.Unmarshal(line, &one); err != nil || one.Size < 0 {
			return errors.New("the files cannot be read")
		}
		if err := c.store.Put(one.Sum, io.LimitReader(in, one.Size)); err != nil {
			return err
		}
	}
}

// events writes one event per line, as they happen. With ?skip=, it leaves out the first ones.
func (c *Coordinator) events(w http.ResponseWriter, r *http.Request) {
	id, err := number(r)
	if err == nil {
		_, err = c.ledger.Task(id)
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(api.Failure{Error: err.Error()})
		return
	}
	skip, _ := strconv.Atoi(r.URL.Query().Get("skip"))
	w.Header().Set("Content-Type", "application/x-ndjson")
	flush := http.NewResponseController(w)
	_ = flush.Flush()
	out := json.NewEncoder(w)
	// If this fails, the reader sees that there was no end, and asks again.
	_ = c.Events(r.Context(), id, func(e api.Event) error {
		if skip > 0 && e.Kind != api.EventEnd {
			skip--
			return nil
		}
		if err := out.Encode(e); err != nil {
			return err
		}
		return flush.Flush()
	})
}
