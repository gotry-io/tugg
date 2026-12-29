package mac

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/engine/enginetest"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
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
	l := connectMachines(t, at)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if text, err := l.shell(ctx, fmt.Sprintf(`mkdir -p "%[1]s" && cp -Rc "%[2]s" "%[1]s/system"`, l.folder, system)); err != nil {
		t.Fatal(text, err)
	}
	return l
}

func connectMachines(t *testing.T, at string) *lab {
	t.Helper()
	l := &lab{at: at}
	var err error
	if l.dir, err = os.MkdirTemp("", "tugg"); err != nil {
		t.Fatal(err)
	}
	l.connect(t)
	t.Cleanup(func() { l.connection.Close(); os.RemoveAll(l.dir) })
	l.Engine = l.installation(t, enginetest.Build(t, "darwin", "arm64", "./cmd/tugg-virtual"))
	l.folder += site.Machines
	t.Cleanup(func() { l.gone(t) })
	return l
}

// TestPrepare makes the systems, for which TUGG_TEST_PREPARE names a Mac with 60 GB free, and perhaps an installer
// that is there already: mac.example.com:Downloads/restore.ipsw
func TestPrepare(t *testing.T) {
	at, installer, _ := strings.Cut(os.Getenv("TUGG_TEST_PREPARE"), ":")
	if at == "" {
		t.Skip("TUGG_TEST_PREPARE names no Mac on which macOS for machines can be prepared")
	}
	l := connectMachines(t, at)
	t.Cleanup(func() {
		for _, item := range must(l.List(context.Background())) {
			if err := l.Remove(context.Background(), item); err != nil {
				t.Error(err)
			}
		}
	})
	before, err := l.Look(t.Context())
	if err != nil || before.Has != "" || before.Fetch < 10<<30 || before.Needs < before.Fetch || before.Free < 1<<30 {
		t.Fatalf("before: %+v, %v", before, err)
	}
	if installer != "" {
		_, build, _ := strings.Cut(before.Newest, "-")
		if text, err := l.shell(t.Context(), fmt.Sprintf(`mkdir -p "%[1]s/making" && cp -c "%[2]s" "%[1]s/making/installer-%[3]s.ipsw"`, l.folder, installer, build)); err != nil {
			t.Fatal(text, err)
		}
	}
	if err := l.Prepare(t.Context(), func(n site.News) { t.Logf("%s passing=%v", n.Text, n.Passing) }); err != nil {
		t.Fatal(err)
	}
	if after, err := l.Look(t.Context()); err != nil || after.Has != before.Newest || after.Lacks != "" {
		t.Errorf("after: %+v, %v", after, err)
	}
	if text, err := l.shell(t.Context(), fmt.Sprintf(`cd "%s"; ls; du -shc system/*`, l.folder)); err != nil || strings.Contains(text, "making") {
		t.Errorf("left are %s, %v", text, err)
	} else {
		t.Log(text)
	}
	enginetest.TestSystems(t, l, l.alone())

	// Where it could not be made smaller, the same command tries only that again.
	if text, err := l.shell(t.Context(), fmt.Sprintf(`cd "%s/system" && rm -r small && sed -i "" "s/\"small\":true/\"small\":false,\"why\":\"x\"/" about`, l.folder)); err != nil {
		t.Fatal(text, err)
	}
	if now, err := l.Look(t.Context()); err != nil || now.Has != before.Newest || now.Lacks != "x" || now.Fetch != 0 || now.Needs == 0 {
		t.Errorf("without the smaller one: %+v, %v", now, err)
	}
	if about, err := l.Describe(t.Context()); err != nil || !strings.Contains(about.Note, "smaller: x.") {
		t.Errorf("without the smaller one: %+v, %v", about, err)
	}
	if err := l.Prepare(t.Context(), func(n site.News) { t.Logf("%s passing=%v", n.Text, n.Passing) }); err != nil {
		t.Fatal(err)
	}
	if now, err := l.Look(t.Context()); err != nil || now.Has != before.Newest || now.Lacks != "" || now.Needs != 0 {
		t.Errorf("after another try: %+v, %v", now, err)
	}
}

// An installer that does not work is tried again, and nothing counts as prepared.
func TestADamagedInstaller(t *testing.T) {
	at, _, _ := strings.Cut(os.Getenv("TUGG_TEST_MACHINES"), ":")
	if at == "" {
		t.Skip("TUGG_TEST_MACHINES names no Mac with a prepared macOS for machines")
	}
	l := connectMachines(t, at)
	before, err := l.Look(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, build, _ := strings.Cut(before.Newest, "-")
	if text, err := l.shell(t.Context(), fmt.Sprintf(`mkdir -p "%[1]s/making" && echo damaged > "%[1]s/making/installer-%[2]s.ipsw"`, l.folder, build)); err != nil {
		t.Fatal(text, err)
	}
	again := 0
	err = l.Prepare(t.Context(), func(n site.News) {
		if strings.Contains(n.Text, "tries it again") {
			again++
		}
	})
	if err == nil || !strings.Contains(err.Error(), "installing macOS") || again != 2 {
		t.Errorf("after %d more tries: %v", again, err)
	}
	if now, err := l.Look(t.Context()); err != nil || now.Has != "" || now.Fetch != 0 {
		t.Errorf("after it: %+v, %v", now, err)
	}
	if text, err := l.shell(t.Context(), fmt.Sprintf(`rm -r "%s"`, l.folder)); err != nil {
		t.Error(text, err)
	}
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

// Each system starts, also with an Xcode that nobody has used yet.
func TestSystems(t *testing.T) {
	l := newMachines(t)
	enginetest.TestSystems(t, l, l.alone())
}
