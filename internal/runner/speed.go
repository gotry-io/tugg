package runner

import (
	"bytes"
	"compress/flate"
	"io"
	"math/rand/v2"
	"time"
)

// Speed says how fast one processor of this machine is, in megabytes per second that it
// compresses. Compressing is work of the kind that tools do, and no processor has a shortcut for
// it as many have for checksums. The best try in a fifth of a second counts, since others may be at
// work, and a processor that was idle takes a moment to reach its full speed.
func Speed() float64 {
	words := rand.New(rand.NewPCG(1, 2))
	var text bytes.Buffer
	for text.Len() < 1<<20 {
		text.WriteString([]string{"func ", "return ", "err ", "!= ", "nil ", "{\n", "}\n", "\t", "x", "y1"}[words.IntN(10)])
	}
	w, err := flate.NewWriter(io.Discard, flate.DefaultCompression)
	if err != nil {
		panic(err) // the level is one that exists
	}
	best := time.Hour
	for end := time.Now().Add(time.Second / 5); time.Now().Before(end); {
		w.Reset(io.Discard)
		began := time.Now()
		_, _ = w.Write(text.Bytes()) // to nowhere, which cannot fail
		_ = w.Close()
		best = min(best, time.Since(began))
	}
	return float64(text.Len()) / (1 << 20) / best.Seconds()
}
