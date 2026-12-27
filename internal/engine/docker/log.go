package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/gotry-io/tugg/internal/engine"
)

const (
	// behind is how far before the newest entry the log is read again after a connection
	// broke, in seconds. The two outputs of a command are written down side by side, so the
	// times in a log are not quite in order, and a machine's clock can be set back a little.
	behind = 60

	// maxFrame is far above the 16 KB into which Docker divides long lines.
	maxFrame = 1 << 20
)

// A place counts the entries since a second. Docker can leave out what is older than a time,
// and it always gives the entries in the same order. So "the first n since second s have been
// seen" names a place exactly, however many entries have the same time.
type place struct {
	since int64
	total int
	each  map[int64]int // the same by second, for moving the beginning forward
}

func parsePlace(p engine.Position) (since int64, total int, err error) {
	if p == "" {
		return 0, 0, nil
	}
	second, count, ok := strings.Cut(string(p), ":")
	since, err = strconv.ParseInt(second, 10, 64)
	total, err2 := strconv.Atoi(count)
	if !ok || err != nil || err2 != nil || since < 0 || total < 0 {
		return 0, 0, fmt.Errorf("not a position in a log: %q", p)
	}
	return since, total, nil
}

func (p *place) position() engine.Position {
	return engine.Position(strconv.FormatInt(p.since, 10) + ":" + strconv.Itoa(p.total))
}

func (p *place) add(at int64) {
	if at < p.since {
		// Docker leaves such an entry out when it is asked for those since then.
		return
	}
	p.each[at]++
	p.total++
	if at-behind <= p.since {
		return
	}
	p.since = at - behind
	for second, n := range p.each {
		if second < p.since {
			p.total -= n
			delete(p.each, second)
		}
	}
}

// Follow reads the log until the container has ended.
func (e *Engine) Follow(ctx context.Context, attempt string, from engine.Position, each func(engine.Entry) error) error {
	for {
		// The state is asked for first: what an ended container has written is all there is.
		state, err := e.state(ctx, attempt)
		if err != nil {
			return err
		}
		if state.Status == container.StateCreated {
			return fmt.Errorf("the attempt %s was not started: %w", attempt, engine.ErrUnknown)
		}
		done := ended(state)
		from, err = e.read(ctx, attempt, from, !done, each)
		if err != nil {
			return fmt.Errorf("reading the log of the attempt %s: %w", attempt, err)
		}
		if done {
			return nil
		}
		// Docker has ended the log, normally because the container has ended.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// read passes on the entries after a position, and returns the last one.
func (e *Engine) read(ctx context.Context, attempt string, from engine.Position, follow bool, each func(engine.Entry) error) (engine.Position, error) {
	since, seen, err := parsePlace(from)
	if err != nil {
		return from, err
	}
	options := client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Follow: follow}
	if since > 0 {
		options.Since = strconv.FormatInt(since, 10)
	}
	logs, err := e.api.ContainerLogs(ctx, e.container(attempt), options)
	if errdefs.IsNotFound(err) {
		return from, engine.ErrUnknown
	}
	if err != nil {
		return from, err
	}
	defer logs.Close()
	in := bufio.NewReaderSize(logs, 64<<10)
	at := place{since: since, each: map[int64]int{}}
	for {
		stream, frame, err := readFrame(in)
		if errors.Is(err, io.EOF) {
			return from, nil
		}
		if err != nil {
			return from, err
		}
		if stream == streamSystem {
			return from, fmt.Errorf("a message of the engine: %.500s", frame)
		}
		stamp, text, ok := bytes.Cut(frame, []byte{' '})
		when, err := time.Parse(time.RFC3339Nano, string(stamp))
		if !ok || err != nil {
			return from, fmt.Errorf("an entry without a time: %.100q", frame)
		}
		at.add(when.Unix())
		if seen > 0 {
			seen--
			continue
		}
		from = at.position()
		if err := each(engine.Entry{Error: stream == streamError, Text: text, After: from}); err != nil {
			return from, err
		}
	}
}

// Docker sends the outputs of a container over one connection, in frames. Each begins with the
// number of the stream, three empty bytes and its length.
const (
	streamOutput = 1
	streamError  = 2
	streamSystem = 3
)

func readFrame(in io.Reader) (stream byte, frame []byte, err error) {
	var head [8]byte
	if _, err := io.ReadFull(in, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[4:])
	if head[0] < streamOutput || head[0] > streamSystem || n > maxFrame {
		return 0, nil, fmt.Errorf("not a frame of a container's output: % x", head)
	}
	frame = make([]byte, n)
	if _, err := io.ReadFull(in, frame); err != nil {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return head[0], frame, nil
}
