package runner

import (
	"bytes"
	"fmt"
	"io"
	"sync"
)

// A log passes on what a command writes, up to half its limit. Of the rest it keeps the last
// part, as large as the other half, and shows that when the command has ended. A command that
// writes without end thus costs a bounded amount, and the end of its log, where the reason of
// a failure is, is still there.
type log struct {
	mu    sync.Mutex
	out   io.Writer
	err   io.Writer
	head  int64 // still to be passed on; the last part of it may be a chunk longer
	limit int64 // of the tail
	tail  []chunk
	size  int64
	left  int64 // bytes left out
	full  bool
}

type chunk struct {
	to   io.Writer
	text []byte
}

const (
	chunkSize = 32 << 10

	// Engines keep a time with every line, and a chunk takes memory besides its text. Both
	// count, so that short lines are bounded like long ones.
	lineOverhead  = 32
	chunkOverhead = 64
)

func cost(b []byte) int64 {
	return int64(len(b)) + lineOverhead*int64(bytes.Count(b, []byte{'\n'}))
}

func newLog(out, err io.Writer, limit int64) *log {
	return &log{out: out, err: err, head: limit / 2, limit: limit / 2}
}

// from copies a stream of the command until it ends.
func (l *log) from(r io.Reader, to io.Writer) {
	b := make([]byte, chunkSize)
	for {
		n, err := r.Read(b)
		l.write(to, b[:n])
		if err != nil {
			return
		}
	}
}

func (l *log) write(to io.Writer, b []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(b) == 0 {
		return
	}
	if l.head > 0 {
		to.Write(b) // nobody is left to tell when the engine does not take the log
		l.head -= cost(b)
		return
	}
	if !l.full {
		l.full = true
		fmt.Fprintf(l.err, "\ntugg: The log has reached %s. What follows is shown when the command has ended.\n", size(l.limit))
	}
	if last := len(l.tail) - 1; last >= 0 && l.tail[last].to == to && len(l.tail[last].text)+len(b) <= chunkSize {
		l.tail[last].text = append(l.tail[last].text, b...)
		l.size += cost(b)
	} else {
		l.tail = append(l.tail, chunk{to, append([]byte(nil), b...)})
		l.size += cost(b) + chunkOverhead
	}
	for len(l.tail) > 1 {
		first := cost(l.tail[0].text) + chunkOverhead
		if l.size-first < l.limit {
			break
		}
		l.size -= first
		l.left += int64(len(l.tail[0].text))
		l.tail = l.tail[1:]
	}
}

// finish shows the end of a long log.
func (l *log) finish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.left > 0 {
		fmt.Fprintf(l.err, "tugg: %s of the log are left out here.\n", size(l.left))
	}
	for _, c := range l.tail {
		c.to.Write(c.text)
	}
	l.tail = nil
}

func size(n int64) string {
	switch {
	case n < 10<<10:
		return fmt.Sprintf("%d bytes", n)
	case n < 10<<20:
		return fmt.Sprintf("%d KB", n>>10)
	default:
		return fmt.Sprintf("%d MB", n>>20)
	}
}
