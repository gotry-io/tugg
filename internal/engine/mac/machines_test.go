package mac

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine/enginetest"
)

// newMachines uses a Mac whose owner lets tugg start machines with macOS. TUGG_TEST_MACHINES has its address for
// ssh and the directory with the prepared systems, which the test copies:
// mac.example.com:.tugg/<installation>-macos/system
func newMachines(t *testing.T) *lab {
	t.Helper()
	at, system, ok := strings.Cut(os.Getenv("TUGG_TEST_MACHINES"), ":")
	if !ok {
		t.Skip("TUGG_TEST_MACHINES names no Mac with a prepared macOS for machines")
	}
	l := &lab{at: at}
	var err error
	if l.dir, err = os.MkdirTemp("", "tugg"); err != nil {
		t.Fatal(err)
	}
	l.connect(t)
	t.Cleanup(func() { l.connection.Close(); os.RemoveAll(l.dir) })
	l.Engine = l.installation(t, enginetest.Build(t, "darwin", "arm64", "./cmd/tugg-virtual"))
	l.folder += "-macos"
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if text, err := l.shell(ctx, fmt.Sprintf(`mkdir -p "%[1]s" && cp -Rc "%[2]s" "%[1]s/system"`, l.folder, system)); err != nil {
		t.Fatal(text, err)
	}
	t.Cleanup(func() { l.gone(t) })
	return l
}

func (l *lab) alone() enginetest.Outside {
	o := l.outside()
	o.Alone = true
	return o
}

func TestMachines(t *testing.T) {
	l := newMachines(t)
	enginetest.Test(t, l, l.alone())
}

func TestAlone(t *testing.T) {
	l := newMachines(t)
	enginetest.TestAlone(t, l, enginetest.Mac{Outside: l.alone(), Reconnect: l.reconnect})
}

// A cache that cannot be read costs an attempt, but not the step: it did not begin, and the next one finds an empty
// cache.
func TestADamagedCache(t *testing.T) {
	l := newMachines(t)
	enginetest.TestDamagedCache(t, l, l.alone(), func(volume string) {
		// The disk begins with the table of its partitions, and the file system comes after the first megabyte.
		if text, err := l.shell(t.Context(), fmt.Sprintf(`dd if=/dev/urandom of="%s" bs=1m seek=1 count=80 conv=notrunc 2>&1`, l.place("volumes", volume))); err != nil {
			t.Fatal(text, err)
		}
	})
}

// The part of tugg that sees to the machines ends at once.
func TestMachinesInterrupted(t *testing.T) {
	for name, signal := range map[string]string{"shutdown": "TERM", "power cut": "KILL"} {
		t.Run(name, func(t *testing.T) {
			l := newMachines(t)
			enginetest.TestInterrupted(t, l, l.alone(), func(t *testing.T) {
				if text, err := l.shell(t.Context(), fmt.Sprintf(`pkill -%s -f "mac %s supervise"`, signal, l.name)); err != nil {
					t.Fatal(text, err)
				}
			})
			for _, item := range must(l.List(t.Context())) {
				if err := l.Remove(t.Context(), item); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
