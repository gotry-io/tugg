package coordinator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
)

// A journal is what a person sees of a task, in a file: what tugg says and what the steps
// write. Each part of a step's log is written together with its position, so after a restart
// the log goes on exactly where the file ends.
type journal struct {
	mu       sync.Mutex
	file     *os.File
	size     int64
	attempt  int64
	position engine.Position // in the log of the attempt
	changed  chan struct{}   // closed when there is more, or when the task has ended
	ended    bool
}

type entry struct {
	Kind     api.EventKind   `json:"kind"`
	Attempt  int64           `json:"attempt,omitempty"`
	Position engine.Position `json:"position,omitempty"`
	Size     int             `json:"size"`
}

const maxEntry = 2 << 20

func readEntry(in *bufio.Reader) (e entry, text []byte, length int64, err error) {
	line, err := in.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && len(line) > 0 {
			err = io.ErrUnexpectedEOF
		}
		return e, nil, 0, err
	}
	length = int64(len(line))
	if err := json.Unmarshal(line, &e); err != nil {
		return e, nil, 0, err
	}
	if e.Size < 0 || e.Size > maxEntry {
		return e, nil, 0, fmt.Errorf("an entry of %d bytes", e.Size)
	}
	text = make([]byte, e.Size+1)
	if _, err := io.ReadFull(in, text); err != nil {
		return e, nil, 0, io.ErrUnexpectedEOF
	}
	return e, text[:e.Size], length + int64(len(text)), nil
}

// openJournal reads an existing file to its last complete entry, and goes on from there.
func openJournal(path string) (*journal, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	j := &journal{file: f, changed: make(chan struct{})}
	in := bufio.NewReaderSize(f, 64<<10)
	for {
		e, _, n, err := readEntry(in)
		if err != nil {
			break
		}
		j.size += n
		if e.Attempt > 0 {
			j.attempt, j.position = e.Attempt, e.Position
		}
	}
	if err := f.Truncate(j.size); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if _, err := f.Seek(j.size, io.SeekStart); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return j, nil
}

func (j *journal) add(e entry, text []byte) error {
	e.Size = len(text)
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	b = append(append(append(b, '\n'), text...), '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err := j.file.WriteAt(b, j.size); err != nil {
		return fmt.Errorf("writing the log: %w", err)
	}
	j.size += int64(len(b))
	if e.Attempt > 0 {
		j.attempt, j.position = e.Attempt, e.Position
	}
	close(j.changed)
	j.changed = make(chan struct{})
	return nil
}

// from says where the log of an attempt goes on.
func (j *journal) from(attempt int64) engine.Position {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.attempt != attempt {
		return ""
	}
	return j.position
}

func (j *journal) sync() error { return j.file.Sync() }

// end tells the readers that there will be no more.
func (j *journal) end() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.ended {
		j.ended = true
		close(j.changed)
	}
}

// follow passes on the entries of a journal's file. With a journal, it waits for more until
// the journal ends.
func follow(ctx context.Context, path string, j *journal, each func(api.Event) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var at int64
	for {
		var changed chan struct{}
		ended := true
		until := int64(1) << 62
		if j != nil {
			j.mu.Lock()
			until, changed, ended = j.size, j.changed, j.ended
			j.mu.Unlock()
		}
		in := bufio.NewReaderSize(io.NewSectionReader(f, at, until-at), 64<<10)
		for {
			e, text, n, err := readEntry(in)
			if err != nil {
				break // the end, or an entry that a restart will cut off
			}
			at += n
			if err := each(api.Event{Kind: e.Kind, Text: text}); err != nil {
				return err
			}
		}
		if ended {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
