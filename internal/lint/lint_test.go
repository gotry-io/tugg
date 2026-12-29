// Package lint checks what the documents promise about the source.
package lint

import (
	"bufio"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/gotry-io/tugg/"

var root = filepath.Join("..", "..")

// foreign are the modules outside the standard library, and the only packages that use them.
var foreign = map[string][]string{
	"cmd/tugg":                    {"github.com/mattn/go-isatty"},
	"internal/config":             {"github.com/BurntSushi/toml"},
	"internal/engine/docker":      {"github.com/moby/moby/", "github.com/containerd/errdefs", "github.com/distribution/reference"},
	"internal/engine/mac/machine": {"golang.org/x/sys/unix", "golang.org/x/crypto/ssh"},
	"internal/engine/mac/sandbox": {"golang.org/x/sys/unix"},
	"internal/engine/mac/site":    {"golang.org/x/sys/unix"},
	"internal/ledger":             {"modernc.org/sqlite"},
	"internal/macos":              {"golang.org/x/sys/unix"},
	"internal/project":            {"github.com/BurntSushi/toml"},
	"internal/virtual/mac":        {"golang.org/x/sys/unix", "github.com/containers/gvisor-tap-vsock/pkg/transport"},
	"internal/virtual/network":    {"golang.org/x/sys/unix", "github.com/containers/gvisor-tap-vsock/pkg/", "github.com/sirupsen/logrus"},
	"internal/vz":                 {"github.com/ebitengine/purego"},
}

var tableRow = regexp.MustCompile("^\\| `([^`]+)` \\|.*\\|([^|]*)\\|$")
var quoted = regexp.MustCompile("`([^`]+)`")

// table reads which package may use which from docs/architecture.md, Packages.
func table(t *testing.T) map[string][]string {
	f, err := os.Open(filepath.Join(root, "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	all := map[string][]string{}
	inside := false
	for lines := bufio.NewScanner(f); lines.Scan(); {
		line := lines.Text()
		if strings.HasPrefix(line, "## ") {
			inside = line == "## Packages"
		}
		m := tableRow.FindStringSubmatch(line)
		if !inside || m == nil {
			continue
		}
		all[m[1]] = []string{}
		for _, q := range quoted.FindAllStringSubmatch(m[2], -1) {
			all[m[1]] = append(all[m[1]], "internal/"+q[1])
		}
	}
	if len(all) < 10 {
		t.Fatalf("found only %d packages in the table", len(all))
	}
	return all
}

func TestPackages(t *testing.T) {
	allowed := table(t)
	checked := 0
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && name != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "private") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		checked++
		rel, err := filepath.Rel(root, filepath.Dir(name))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		may, ok := allowed[pkg]
		if !ok {
			t.Errorf("%s is not in the table of docs/architecture.md", pkg)
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			used, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if own, ok := strings.CutPrefix(used, module); ok {
				if !slices.Contains(may, own) {
					t.Errorf("%s uses %s, which the table of docs/architecture.md does not allow", name, own)
				}
			} else if strings.Contains(strings.Split(used, "/")[0], ".") {
				if !slices.ContainsFunc(foreign[pkg], func(prefix string) bool { return strings.HasPrefix(used, prefix) }) {
					t.Errorf("%s uses %s", name, used)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 10 {
		t.Fatalf("only %d files were checked", checked)
	}
}

// machine matches paths on somebody's computer, which tools write into the files they make.
var machine = regexp.MustCompile(`(^|[^\w.])(/Users|/home|/Volumes|/private/tmp|(/private)?/var/folders|[A-Z]:\\Users)[/\\][\w.-]`)

// everyMac has these.
var everyMac = regexp.MustCompile(`/Users/(Shared|tugg)\b`)

func TestNoPathsOfAMachine(t *testing.T) {
	for text, want := range map[string]bool{
		"# from /private/tmp/a": true, `C:\Users\a`: true, "/home/a": true, "/private/var/folders/a": true,
		"https://example.com/home/a": false, "/private/": false, "/homepage/a": false,
	} {
		if machine.MatchString(text) != want {
			t.Errorf("%s: want %t", text, want)
		}
	}
	list := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	list.Dir = root
	names, err := list.Output()
	if err != nil {
		t.Skipf("Git does not know this directory: %v", err)
	}
	for name := range strings.SplitSeq(strings.TrimRight(string(names), "\x00"), "\x00") {
		if path.Base(name) == "lint_test.go" {
			continue
		}
		text, err := os.ReadFile(filepath.Join(root, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if at := machine.Find(everyMac.ReplaceAll(text, nil)); at != nil {
			t.Errorf("%s contains a path of somebody's machine: %q", name, at)
		}
	}
}
