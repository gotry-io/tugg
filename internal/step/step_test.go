package step

import (
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/runner"
)

func TestIdentities(t *testing.T) {
	file := func(path, sum string) runner.File { return runner.File{Path: path, Sum: sum, Size: 1} }
	usual := func() runner.Step {
		return runner.Step{Command: []string{"make", "check"}, Files: []runner.File{file("a", "1"), file("b", "2")}, Outputs: []string{"x"}}
	}
	base := Base("image@sha256:1", "arm64")
	want := Of(base, usual())

	// What does not change the result does not change the identity.
	for name, change := range map[string]func(*runner.Step){
		"order of files": func(s *runner.Step) { s.Files[0], s.Files[1] = s.Files[1], s.Files[0] },
		"limits":         func(s *runner.Step) { s.TimeLimit, s.LogLimit, s.KeepFree = time.Hour, 1, 1 },
		"caches":         func(s *runner.Step) { s.Caches = []string{"/x"} },
	} {
		s := usual()
		if change(&s); Of(base, s) != want {
			t.Errorf("%s: another identity", name)
		}
	}
	seen := map[ID]string{want: "usual"}
	differs := func(name string, id ID) {
		if other, ok := seen[id]; ok {
			t.Errorf("%s has the identity of %s", name, other)
		}
		seen[id] = name
	}
	for name, change := range map[string]func(*runner.Step){
		"command":            func(s *runner.Step) { s.Command[1] = "test" },
		"words of a command": func(s *runner.Step) { s.Command = []string{"make check"} },
		"contents":           func(s *runner.Step) { s.Files[0].Sum = "3" },
		"path":               func(s *runner.Step) { s.Files[0].Path = "c" },
		"executable":         func(s *runner.Step) { s.Files[0].Exec = true },
		"a link":             func(s *runner.Step) { s.Files[0] = runner.File{Path: "a", Link: "b"} },
		"a file less":        func(s *runner.Step) { s.Files = s.Files[:1] },
		"Git":                func(s *runner.Step) { s.Git = true },
		"directory":          func(s *runner.Step) { s.Dir = "sub" },
		"outputs":            func(s *runner.Step) { s.Outputs = nil },
		"variables":          func(s *runner.Step) { s.Env = []string{"A=1"} },
		"own containers":     func(s *runner.Step) { s.Containers = true },
		"a program outside":  func(s *runner.Step) { s.Outside = []string{"/usr/sbin/sshd"} },
	} {
		s := usual()
		change(&s)
		differs(name, Of(base, s))
	}
	lock := []runner.File{file("lock", "1")}
	one := Installed(base, "install", lock)
	differs("another image", Of(Base("image@sha256:2", "arm64"), usual()))
	differs("another architecture", Of(Base("image@sha256:1", "amd64"), usual()))
	differs("something installed", Of(one, usual()))
	differs("another command installed", Of(Installed(base, "install more", lock), usual()))
	differs("another lock file", Of(Installed(base, "install", []runner.File{file("lock", "2")}), usual()))
	differs("installed twice", Of(Installed(one, "install", lock), usual()))
}
