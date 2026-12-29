package virtual

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// pretended is a program that writes down what it is asked, and answers as a file says.
const pretended = `#!/bin/sh
here=$(dirname "$0")/..
echo "$@" >> "$here/asked"
[ "$1" = put ] && cat > "$here/disk"
[ -f "$here/answer-$1" ] && . "$here/answer-$1"
exit 0
`

type trial struct {
	t    *testing.T
	home string
	*Host
	runs int // how many scripts
}

func newTrial(t *testing.T) *trial {
	if _, err := exec.LookPath("shasum"); err != nil {
		t.Skip("this machine has no shasum, as every Mac has")
	}
	one := &trial{t: t, home: t.TempDir()}
	one.again()
	return one
}

// again connects anew.
func (one *trial) again() {
	one.Host = New("me", func(ctx context.Context, script string) *exec.Cmd {
		if strings.ContainsAny(script, "'\n") {
			one.t.Errorf("it does not pass through ssh: %q", script)
		}
		one.runs++
		c := exec.CommandContext(ctx, "sh", "-c", script)
		c.Env = append(os.Environ(), "HOME="+one.home)
		return c
	}, []byte(pretended), []byte("the guest"))
}

func (one *trial) at(name string) string { return filepath.Join(one.home, ".tugg", "me", name) }

func (one *trial) answers(command, script string) {
	one.t.Helper()
	if err := os.WriteFile(one.at("answer-"+command), []byte(script), 0o600); err != nil {
		one.t.Fatal(err)
	}
}

func (one *trial) read(name string) string {
	b, _ := os.ReadFile(one.at(name))
	return string(b)
}

func TestTheProgramIsBrought(t *testing.T) {
	one, ctx := newTrial(t), t.Context()
	if all, err := one.Running(ctx); err != nil || len(all) > 0 {
		t.Errorf("before anything was brought, %v run, %v", all, err)
	}
	if err := one.Remove(ctx); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(one.home, ".tugg")); err == nil {
		t.Error("asking and removing brings something")
	}
	if missing, err := one.Missing(ctx); err != nil || len(missing) > 0 {
		t.Errorf("%v is missing, %v", missing, err)
	}
	if got := one.read("asked"); got != "missing "+disk+"\n" {
		t.Errorf("it was asked %q", got)
	}
	programs := func() []string {
		all, err := filepath.Glob(one.at("program-*"))
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	brought := programs()
	if len(brought) != 1 {
		t.Fatalf("there are %v", brought)
	}

	// It is brought once, unless somebody has damaged it. An older one goes away.
	before := one.runs
	if err := one.Fetch(ctx); err != nil || one.runs != before+1 {
		t.Errorf("another request took %d scripts, %v", one.runs-before, err)
	}
	if err := os.WriteFile(filepath.Join(brought[0], "guest"), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(one.at("program-old"), 0o700); err != nil {
		t.Fatal(err)
	}
	one.again()
	if err := one.Fetch(ctx); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(brought[0], "guest")); string(b) != "the guest" || !slices.Equal(programs(), brought) {
		t.Errorf("the guest is %q, and there are %v", b, programs())
	}
}

func TestWhatTheMacAnswers(t *testing.T) {
	one, ctx := newTrial(t), t.Context()
	if err := one.Start(ctx, 3, "mine", 4, 5<<30); err != nil {
		t.Error(err)
	}
	if want := "start 3 mine " + disk + " 4 5120\n"; one.read("asked") != want {
		t.Errorf("it was asked %q, want %q", one.read("asked"), want)
	}
	if err := one.Put(ctx, strings.NewReader("a disk")); err != nil || one.read("disk") != "a disk" {
		t.Errorf("it has got %q, %v", one.read("disk"), err)
	}
	one.answers("missing", "echo disk vfkit")
	if missing, err := one.Missing(ctx); err != nil || !slices.Equal(missing, []string{MissingDisk, MissingProgram}) {
		t.Errorf("%v is missing, %v", missing, err)
	}
	one.answers("start", "echo missing")
	if err := one.Start(ctx, 3, "mine", 4, 5<<30); !errors.Is(err, ErrLacking) {
		t.Errorf("without a disk, starting says %v", err)
	}
	one.answers("start", "echo tugg: the framework says no >&2; exit 1")
	if err := one.Start(ctx, 3, "mine", 4, 5<<30); !errors.Is(err, ErrFailed) || !strings.HasSuffix(err.Error(), ": the framework says no") {
		t.Errorf("a machine that does not start says %v", err)
	}
	one.answers("start", "echo the connection broke >&2; exit 255") // as ssh does, and that is no answer of the Mac
	if err := one.Start(ctx, 3, "mine", 4, 5<<30); errors.Is(err, ErrFailed) || err == nil || err.Error() != "the connection broke" {
		t.Errorf("a broken connection says %v", err)
	}
	// Whoever is killed there on this side, the Mac's part notices it by its input.
	one.answers("start", `exec 3<&0; (cat <&3 > /dev/null; echo over > "$HOME/.tugg/me/over") & echo began > "$HOME/.tugg/me/began"; wait`)
	until := func(name string) {
		for began := time.Now(); one.read(name) == ""; time.Sleep(10 * time.Millisecond) {
			if time.Since(began) > 20*time.Second {
				t.Errorf("nothing says that it is %s", name)
				return
			}
		}
	}
	short, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		until("began")
	}()
	if err := one.Start(short, 3, "mine", 4, 5<<30); !errors.Is(err, context.Canceled) {
		t.Errorf("a machine that starts until nobody waits any longer says %v", err)
	}
	until("over")
	one.answers("use", "echo 12345")
	if use, err := one.Use(ctx, 3); use != 12345 || err != nil {
		t.Errorf("it uses %d, %v", use, err)
	}
	one.answers("running", "echo 1 mine; echo 13 yours")
	if all, err := one.Running(ctx); !maps.Equal(all, map[int]string{1: "mine", 13: "yours"}) || err != nil {
		t.Errorf("%v run, %v", all, err)
	}
	one.answers("sizes", "echo 1 4096; echo 13 0")
	if all, err := one.Sizes(ctx); !maps.Equal(all, map[int]int64{1: 4096, 13: 0}) || err != nil {
		t.Errorf("they take %v, %v", all, err)
	}
	if err := one.Delete(ctx, 13); err != nil || !strings.HasSuffix(one.read("asked"), "delete 13\n") {
		t.Errorf("deleting one, it was asked %q, %v", one.read("asked"), err)
	}
	for _, answer := range []string{"what is that", "1"} {
		one.answers("running", "echo "+answer)
		if _, err := one.Running(ctx); err == nil {
			t.Errorf("the answer %q is accepted", answer)
		}
	}
}

func TestMemory(t *testing.T) {
	one := newTrial(t)
	memory, err := one.Memory(t.Context())
	if mac := exec.Command("sh", "-c", "[ \"$(uname -sm)\" = \"Darwin arm64\" ]").Run() == nil; err != nil || !mac && memory != 0 {
		t.Errorf("it has %d, %v", memory, err)
	}
}
