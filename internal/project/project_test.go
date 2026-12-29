package project

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

func TestParseForMacOS(t *testing.T) {
	p, err := parse([]byte(`
[environment]
system = "macos"
xcode = "27.2"
outside-sandbox = ["/usr/sbin/sshd"]
caches = [".build", "~/Library/Developer/Xcode/DerivedData"]
shared-caches = ["~/Library/Caches/org.swift.swiftpm"]
[[environment.install]]
run = "swift package resolve"
`))
	if err != nil {
		t.Fatal(err)
	}
	e := p.Environment
	if !e.Known() || !e.OnMac() || e.Xcode != "27.2" || !slices.Equal(e.Outside, []string{"/usr/sbin/sshd"}) || len(e.Install) != 1 ||
		!slices.Equal(e.Caches, []string{"/work/.build", "~/Library/Developer/Xcode/DerivedData"}) || !slices.Equal(e.Shared, []string{"~/Library/Caches/org.swift.swiftpm"}) {
		t.Errorf("the environment is %+v", e)
	}
	p, err = parse([]byte("[environment]\nsystem = \"macos\"\nchanges-system = true\nsip = true\nxcode = \"27.2\""))
	if err != nil || !p.Environment.OnMac() || !p.Environment.ChangesSystem || !p.Environment.Protected || p.Environment.Xcode != "27.2" {
		t.Errorf("with a macOS of its own, it is %+v, %v", p, err)
	}
	for text, known := range map[string]bool{"system = \"macos\"": true, "system = \"linux\"": false, "system = \"linux\"\nimage = \"x\"": true} {
		if p, err := parse([]byte("[environment]\n" + text)); err != nil || p.Environment.Known() != known {
			t.Errorf("%s: %+v, %v", text, p, err)
		}
	}
}

func TestSeveralEnvironments(t *testing.T) {
	const both = `
[environment]
image = "x"
caches = ["target"]
[environments.mac]
system = "macos"
caches = ["build"]
[environments.docker]
containers = true
[command."make install-check"]
in = "mac"
`
	for name, c := range map[string]struct {
		in, command string
		want        Environment
	}{
		"nobody says one":         {"", "make", Environment{Image: "x", Caches: []string{"/work/target"}}},
		"one is asked for":        {"mac", "make", Environment{System: "macos", Caches: []string{"/work/build"}}},
		"the command has one":     {"", "make install-check", Environment{System: "macos", Caches: []string{"/work/build"}}},
		"another one than it has": {"docker", "make install-check", Environment{Containers: true}},
	} {
		p, err := parse([]byte(both))
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Enter(c.in, strings.Fields(c.command)); err != nil || !reflect.DeepEqual(p.Environment, c.want) {
			t.Errorf("%s: it is %+v, %v", name, p.Environment, err)
		}
	}
	p, err := parse([]byte(both))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Enter("mack", []string{"make"}); err == nil || !strings.Contains(err.Error(), "docker, mac") {
		t.Errorf("an environment that does not exist: %v", err)
	}
	if err := (&Project{}).Enter("mac", []string{"make"}); err == nil || !strings.Contains(err.Error(), "[environments.mac]") {
		t.Errorf("without any environment: %v", err)
	}
}

func TestParseRefuses(t *testing.T) {
	const image = "[environment]\nimage = \"x\"\n"
	const mac = "[environment]\nsystem = \"macos\"\n"
	for name, c := range map[string]struct{ text, says string }{
		"installs on nothing":    {"[[environment.install]]\nrun = \"x\"", "needs one"},
		"typing mistake":         {image + "[command.\"make check\"]\nmemroy = \"1GB\"", "memroy"},
		"unknown table":          {image + "[comand.x]\nmemory = \"1GB\"", "comand"},
		"size without unit":      {image + "[command.x]\nmemory = \"6\"", "6GB"},
		"negative size":          {image + "[command.x]\nmemory = \"-6GB\"", "6GB"},
		"time without unit":      {image + "[command.x]\ntimeout = \"20\"", "20m"},
		"output outside":         {image + "[command.x]\noutputs = [\"../x\"]", "../x"},
		"input outside":          {image + "[command.x]\ninputs = [\"/etc/passwd\"]", "/etc/passwd"},
		"cache outside":          {"[environment]\nimage = \"x\"\ncaches = [\"../cache\"]", "below the project"},
		"the project":            {"[environment]\nimage = \"x\"\ncaches = [\"/work\"]", "full path"},
		"in it, with a path":     {"[environment]\nimage = \"x\"\ncaches = [\"/work/x\"]", "below the project"},
		"shared, in it":          {"[environment]\nimage = \"x\"\nshared-caches = [\"cache\"]", "full path"},
		"shared or not":          {"[environment]\nimage = \"x\"\ncaches = [\"/c\"]\nshared-caches = [\"/c\"]", "both"},
		"cache in our place":     {"[environment]\nimage = \"x\"\ncaches = [\"/.tugg/store\"]", "/.tugg/store"},
		"empty install":          {image + "[[environment.install]]\nrun = \" \"", "empty"},
		"two spaces":             {image + "[command.\"make  check\"]\ncpus = 1", "single spaces"},
		"steps, not yet":         {image + "[command.x.step.lint]\nrun = \"make lint\"", "steps"},
		"not TOML at all":        {"image: x", ""},
		"negative processors":    {image + "[command.x]\ncpus = -1", "negative"},
		"no such system":         {"[environment]\nsystem = \"windows\"", "windows"},
		"containers on macOS":    {mac + "containers = true", "cannot start containers"},
		"home in a container":    {image + "caches = [\"~/.npm\"]", "full path"},
		"Xcode on Linux":         {image + "xcode = \"27.2\"", "system"},
		"sandbox on Linux":       {image + "outside-sandbox = [\"/x\"]", "system"},
		"an image on macOS":      {mac + "image = \"x\"", "without an image"},
		"not a version":          {mac + "xcode = \"latest\"", "27.2"},
		"outside, no path":       {mac + "outside-sandbox = [\"sshd\"]", "full path"},
		"macOS for a container":  {image + "changes-system = true", "system"},
		"sip in the sandbox":     {mac + "sip = true", "changes-system"},
		"no sandbox to leave":    {mac + "changes-system = true\noutside-sandbox = [\"/x\"]", "no sandbox"},
		"containers in machines": {mac + "changes-system = true\ncontainers = true", "cannot start containers"},
		"cache of the system":    {mac + "caches = [\"/Library/Caches\"]", "home directory"},
		"the whole home":         {mac + "caches = [\"~/\"]", "home directory"},
		"out of the home":        {mac + "shared-caches = [\"~/../x\"]", "home directory"},
		"home of another":        {mac + "caches = [\"~other/x\"]", "home directory"},
		"no such environment":    {image + "[command.x]\nin = \"mac\"", "mac"},
		"a key of another":       {image + "[environments.mac]\nsystem = \"macos\"\nxcod = \"1\"", "xcod"},
		"a mistake in one":       {image + "[environments.mac]\nxcode = \"27.2\"", "environments.mac"},
		"no name":                {image + "[environments.\"My Mac\"]\nsystem = \"macos\"", "small letters"},
		"no environment":         {"[environments]\nimage = \"x\"", ""},
		"what tugg has there":    {mac + "caches = [\"~/.tugg/x\"]", "home directory"},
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

// The project file in the Git directory is for one user, who has it in all worktrees.
func TestFileOfTheUser(t *testing.T) {
	root := t.TempDir()
	git(t, root, "init", "--quiet")
	write(t, root, map[string]string{"sub/x": "1"})
	git(t, root, "add", ".")
	git(t, root, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "--quiet", "-m", "x")
	other := filepath.Join(t.TempDir(), "other")
	git(t, root, "worktree", "add", "--quiet", other)

	own, err := Local(root)
	if err != nil || filepath.Base(own) != FileName || filepath.Base(filepath.Dir(own)) != ".git" {
		t.Fatalf("it would be in %q, %v", own, err)
	}
	if elsewhere, err := Local(filepath.Join(root, "sub")); err != nil || elsewhere != "" {
		t.Errorf("a directory below the top has %q, %v", elsewhere, err)
	}
	if err := Write(own, []byte("[environment]\nimage = \"own\"\n")); err != nil {
		t.Fatal(err)
	}
	find := func(dir, wantRoot, wantImage string, unused bool) {
		t.Helper()
		p, err := Find(dir)
		if err != nil {
			t.Fatal(err)
		}
		if p.Root != wantRoot || p.Environment.Image != wantImage || (p.Unused != "") != unused {
			t.Errorf("in %s: %+v", dir, p)
		}
	}
	find(root, root, "own", false)
	find(filepath.Join(root, "sub"), root, "own", false)
	find(other, other, "own", false)
	p, err := Find(root)
	if err != nil {
		t.Fatal(err)
	}
	if files, err := p.Files(); err != nil || len(files) != 1 {
		t.Errorf("the project has the files %+v, %v", files, err)
	}

	// It comes before the project's own, but not before that of a directory below.
	write(t, root, map[string]string{FileName: "[environment]\nimage = \"shared\"\n"})
	find(root, root, "own", true)
	find(other, other, "own", false)
	write(t, root, map[string]string{"sub/" + FileName: "[environment]\nimage = \"below\"\n"})
	find(filepath.Join(root, "sub"), filepath.Join(root, "sub"), "below", false)

	if err := os.WriteFile(own, []byte("nonsense"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(root); err == nil || !strings.Contains(err.Error(), own) {
		t.Errorf("one that cannot be read gives %v", err)
	}
}
