package project

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/runner"
)

func TestParse(t *testing.T) {
	p, err := parse([]byte(`
on = ["arm64"]
[environment]
image = "python:3.13"
caches = ["/root/.cache/uv", ".mypy_cache"]
shared-caches = ["/root/.npm"]
[[environment.install]]
run = "pip install uv==0.9.2"
[[environment.install]]
run = "uv sync --frozen"
files = ["pyproject.toml", "uv.lock"]
[command."make check"]
memory = "1.5GB"
cpus = 4
timeout = "20m"
network = false
outputs = ["dist/**"]
on = ["arm64", "fast"]
`))
	if err != nil {
		t.Fatal(err)
	}
	c := p.Commands["make check"]
	if !slices.Equal(p.On, []string{"arm64"}) || !slices.Equal(c.On, []string{"arm64", "fast"}) {
		t.Errorf("it runs on %v, and the command on %v", p.On, c.On)
	}
	if !slices.Equal(p.Environment.Caches, []string{"/root/.cache/uv", "/work/.mypy_cache"}) || !slices.Equal(p.Environment.Shared, []string{"/root/.npm"}) {
		t.Errorf("the environment is %+v", p.Environment)
	}
	if len(p.Environment.Install) != 2 || c.Memory != 3<<29 || c.CPUs != 4 || time.Duration(c.Timeout) != 20*time.Minute || c.Network == nil || *c.Network || c.Git != nil {
		t.Errorf("got %+v", p)
	}
}

func TestParseRefuses(t *testing.T) {
	const image = "[environment]\nimage = \"x\"\n"
	for name, c := range map[string]struct{ text, says string }{
		"installs on nothing": {"[[environment.install]]\nrun = \"x\"", "needs one"},
		"typing mistake":      {image + "[command.\"make check\"]\nmemroy = \"1GB\"", "memroy"},
		"unknown table":       {image + "[comand.x]\nmemory = \"1GB\"", "comand"},
		"size without unit":   {image + "[command.x]\nmemory = \"6\"", "6GB"},
		"negative size":       {image + "[command.x]\nmemory = \"-6GB\"", "6GB"},
		"time without unit":   {image + "[command.x]\ntimeout = \"20\"", "20m"},
		"output outside":      {image + "[command.x]\noutputs = [\"../x\"]", "../x"},
		"input outside":       {image + "[command.x]\ninputs = [\"/etc/passwd\"]", "/etc/passwd"},
		"cache outside":       {"[environment]\nimage = \"x\"\ncaches = [\"../cache\"]", "below the project"},
		"the project":         {"[environment]\nimage = \"x\"\ncaches = [\"/work\"]", "full path"},
		"in it, with a path":  {"[environment]\nimage = \"x\"\ncaches = [\"/work/x\"]", "below the project"},
		"shared, in it":       {"[environment]\nimage = \"x\"\nshared-caches = [\"cache\"]", "full path"},
		"shared or not":       {"[environment]\nimage = \"x\"\ncaches = [\"/c\"]\nshared-caches = [\"/c\"]", "both"},
		"cache in our place":  {"[environment]\nimage = \"x\"\ncaches = [\"/.tugg/store\"]", "/.tugg/store"},
		"empty install":       {image + "[[environment.install]]\nrun = \" \"", "empty"},
		"two spaces":          {image + "[command.\"make  check\"]\ncpus = 1", "single spaces"},
		"steps, not yet":      {image + "[command.x.step.lint]\nrun = \"make lint\"", "steps"},
		"not TOML at all":     {"image: x", ""},
		"negative processors": {image + "[command.x]\ncpus = -1", "negative"},
	} {
		if _, err := parse([]byte(c.text)); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.says)
		}
	}
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		full := filepath.Join(root, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o755), os.WriteFile(full, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = root
	if text, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, text)
	}
}

func TestFiles(t *testing.T) {
	root := t.TempDir()
	git(t, root, "init", "--quiet")
	write(t, root, map[string]string{
		FileName: "[environment]\nimage = \"x\"\n", ".gitignore": "ignored\n", "ignored": "x",
		"tracked": "old", "deleted": "x", "sub/dir/ünï çode": "text",
	})
	git(t, root, "add", ".")
	write(t, root, map[string]string{"tracked": "new", "untracked": "x"})
	if err := errors.Join(os.Remove(filepath.Join(root, "deleted")), os.Chmod(filepath.Join(root, "untracked"), 0o755), os.Symlink("tracked", filepath.Join(root, "link"))); err != nil {
		t.Fatal(err)
	}
	// Another repository inside this one is not part of it.
	write(t, root, map[string]string{"other/file": "x"})
	git(t, filepath.Join(root, "other"), "init", "--quiet")

	p, err := Find(filepath.Join(root, "sub", "dir"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := p.Files()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Path)
	}
	want := []string{".gitignore", "link", "sub/dir/ünï çode", "tracked", FileName, "untracked"}
	if !slices.Equal(names, want) {
		t.Fatalf("the files are %q, want %q", names, want)
	}
	const sumOfNew = "11507a0e2f5e69d5dfa40a62a1bd7b6ee57e6bcd85c67c9b8431b36fff21c437"
	if files[3].Sum != sumOfNew || files[3].Size != 3 || files[1].Link != "tracked" || !files[5].Exec || files[3].Exec {
		t.Errorf("got %+v", files)
	}
	if err := (&runner.Step{Command: []string{"x"}, Files: files, TimeLimit: 1, LogLimit: 1}).Validate(); err != nil {
		t.Error(err)
	}
	if some, err := Select(files, []string{"sub/**", "tracked"}); err != nil || len(some) != 2 {
		t.Errorf("selected %v, %v", some, err)
	}
	if _, err := Select(files, []string{"tracked", "ignored"}); err == nil || !strings.Contains(err.Error(), "ignored") {
		t.Errorf("a pattern that nothing fits gives %v", err)
	}
	if _, err := Find(t.TempDir()); err == nil {
		t.Error("a project was found where there is none")
	}
}

// The files of a submodule are a part of the project, whatever is in them now. One that was not
// fetched is an empty directory, here as on the worker.
func TestFilesOfSubmodules(t *testing.T) {
	library, root := t.TempDir(), t.TempDir()
	for _, dir := range []string{library, root} {
		git(t, dir, "init", "--quiet")
		git(t, dir, "config", "user.name", "x")
		git(t, dir, "config", "user.email", "x@example.com")
	}
	write(t, library, map[string]string{"lib.c": "old", ".gitignore": "*.o\n", "a b/ü.h": "x"})
	git(t, library, "add", ".")
	git(t, library, "commit", "--quiet", "--message", "x")
	write(t, root, map[string]string{"app/main.c": "x"})
	for _, to := range []string{"app/lib", "app/absent"} {
		git(t, root, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", library, to)
	}
	git(t, root, "add", ".")
	git(t, root, "submodule", "--quiet", "deinit", "--force", "app/absent")
	write(t, root, map[string]string{"app/lib/lib.c": "new", "app/lib/lib.o": "x", "app/lib/untracked.c": "x", "app/other/x": "x"})
	git(t, filepath.Join(root, "app", "other"), "init", "--quiet")

	p := &Project{Root: filepath.Join(root, "app")} // the project can be a directory of a repository
	files, err := p.Files()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Path)
	}
	if want := []string{"lib/.gitignore", "lib/a b/ü.h", "lib/lib.c", "lib/untracked.c", "main.c"}; !slices.Equal(names, want) {
		t.Fatalf("the files are %q, want %q", names, want)
	}
	const sumOfNew = "11507a0e2f5e69d5dfa40a62a1bd7b6ee57e6bcd85c67c9b8431b36fff21c437"
	if files[2].Sum != sumOfNew {
		t.Errorf("got %+v", files[2])
	}
}

// Two worktrees of a repository are the same project, and two directories of it are not.
// Two worktrees of a repository are the same project, and two directories of it are not.
func TestIdentity(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	git("init", "--quiet")
	write(t, root, map[string]string{"a/file": "1", "b/file": "2"})
	git("add", ".")
	git("commit", "--quiet", "-m", "x")
	other := filepath.Join(t.TempDir(), "other")
	git("worktree", "add", "--quiet", other)
	is := func(dir string) string {
		t.Helper()
		id, err := (&Project{Root: dir}).Identity()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if one, two := is(root), is(other); one != two || one == ":" {
		t.Errorf("two worktrees are %q and %q", one, two)
	}
	if one, two := is(filepath.Join(root, "a")), is(filepath.Join(other, "a")); one != two || !strings.HasSuffix(one, ":a") {
		t.Errorf("the same directory in two worktrees is %q and %q", one, two)
	}
}
