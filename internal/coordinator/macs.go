package coordinator

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/ledger"
)

// What a Mac needs to give steps machines with macOS (docs/design/macos-machines.md). One worker beside the others
// there starts them.
const (
	macsAtOnce  = 2 // Apple's license allows no more, and macOS starts no third one
	leastForMac = engine.LeastMacOSMemory - engine.MacOSMemory
	usualForMac = 8<<30 - engine.MacOSMemory // for a step that never ran, if it is free
	askAgain    = 2 * time.Second            // whether a machine more can start
)

// macsOf names the worker that starts machines with macOS beside another one. No account can have this name.
func macsOf(name string) string { return name + "#macos" }

// needOf says what a step needs on a worker, from what its last runs used.
func (w *worker) needOf(runs []ledger.Attempt, s api.Settings) need {
	n := expect(runs, s)
	if !w.HasMacs() {
		return n
	}
	// macOS takes the memory of its machine soon after the start, and gives none back before the end.
	if n.fixed = true; n.declared {
		return n
	}
	most := max(leastForMac, w.memory())
	if slices.ContainsFunc(runs, func(a ledger.Attempt) bool { return a.Ending.Usage.Held > 0 }) {
		n.memory = min(max(n.memory, leastForMac), most)
		return n
	}
	n.memory, n.more = leastForMac, min(usualForMac, most)-leastForMac
	if now, known, _ := w.seen(time.Time{}); known && now.Available > 0 {
		n.more = min(n.more, max(0, now.Available-engine.LeastMacOSMemory))
	}
	return n
}

// called is what people call the macOS or the Xcode that a step on a Mac asks for.
func called(image string) string {
	for part := range strings.SplitSeq(image, ",") {
		if version, ok := strings.CutPrefix(part, "xcode:"); ok {
			version, _, _ = strings.Cut(version, "-")
			return "Xcode " + version
		}
		if part == engine.AnyXcode {
			return "Xcode"
		}
	}
	return "macOS"
}

// getting says what a worker does that takes long before it has an image. A Mac fetches nothing.
func (w *worker) getting(image string) string {
	switch name := called(image); {
	case !w.OnMac():
		return fmt.Sprintf("Fetching the image %s.", image)
	case w.HasMacs() && name != "macOS":
		return fmt.Sprintf("Starting %s for the first time in a machine with macOS.", name)
	default:
		return fmt.Sprintf("Looking for %s on %s.", name, w.Machine())
	}
}

// unlessFull does something for which a worker has to start a machine, and waits as long as it cannot start one
// more, because the machines of other programs count too, and one that has just ended for a moment.
func (t *task) unlessFull(w *worker, do func() error) error {
	began, waits := time.Now(), t.record.Waits
	for {
		err := do()
		if !errors.Is(err, engine.ErrFull) {
			if noted := t.waits(waits); err == nil {
				err = noted
			}
			return err
		}
		if time.Since(began) > askAgain {
			why := fmt.Sprintf("Waiting on %s: %v.", w.Machine(), err)
			if t.record.Waits != why {
				t.say("%s", why)
			}
			if err := t.waits(why); err != nil {
				return err
			}
		}
		select {
		case <-time.After(askAgain):
		case <-t.ctx.Done():
			return t.cause()
		}
	}
}

// tooSmallForMacs says why an owner gives too little for a machine with macOS.
func tooSmallForMacs(name string, gives int64, file string) error {
	return fmt.Errorf("a machine with macOS takes at least %s of memory, and %s gives %s to tugg; %s can say how much", megabytes(engine.LeastMacOSMemory), name, megabytes(gives), file)
}
