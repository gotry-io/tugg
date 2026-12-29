package project

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gotry-io/tugg/internal/runner"
)

// recognized gives the environment for files with these contents.
func recognized(t *testing.T, contents map[string]string) (found, error) {
	t.Helper()
	root := t.TempDir()
	write(t, root, contents)
	var files []runner.File
	for name := range contents {
		files = append(files, runner.File{Path: name})
	}
	return recognize(root, files)
}

func TestRecognize(t *testing.T) {
	const uvLock, npmLock, pnpmLock = "version = 1\n", "{}", "lockfileVersion: '9.0'\n"
	for name, c := range map[string]struct {
		files  map[string]string
		image  string
		says   string
		runs   []string // the install commands
		reads  []string // the files of the last one
		caches []string
		shared []string
	}{
		"Go": {
			files:  map[string]string{"go.mod": "module x\n\ngo 1.26\n\ntoolchain go1.27.3\n", "tools/go.mod": "module y\n\ngo 1.25.1\n"},
			image:  "golang:1.27.3",
			says:   "Go 1.27.3 (go.mod)",
			shared: []string{"/go/pkg/mod", "/root/.cache/go-build"},
		},
		"Go, where a module below needs more": {
			files: map[string]string{"go.mod": "module x\ngo 1.26\n", "tools/go.mod": "module y\ngo 1.27\n", "x/testdata/go.mod": "module z\ngo 1.99\n"},
			image: "golang:1.27", says: "Go 1.27 (tools/go.mod)", shared: []string{"/go/pkg/mod", "/root/.cache/go-build"},
		},
		"Python with uv": {
			files:  map[string]string{"pyproject.toml": "[project]\nrequires-python = \">=3.10\"\n[tool.uv]\nrequired-version = \"==0.9.2\"\n", "uv.lock": uvLock},
			image:  "python:3.13",
			says:   "Python 3.13 (pyproject.toml)",
			runs:   []string{"pip install uv==0.9.2", "uv sync --frozen --no-install-workspace"},
			reads:  []string{"uv.lock", "pyproject.toml"},
			caches: []string{".mypy_cache"},
			shared: []string{"/root/.cache/uv"},
		},
		"Python with Poetry": {
			files:  map[string]string{"pyproject.toml": "[tool.poetry.dependencies]\npython = \"~3.12\"\n", "poetry.lock": ""},
			image:  "python:3.12",
			says:   "Python 3.12 (pyproject.toml)",
			runs:   []string{"pip install poetry", "poetry install --no-root --no-interaction"},
			reads:  []string{"poetry.lock", "pyproject.toml"},
			caches: []string{".mypy_cache"},
			shared: []string{"/root/.cache/pypoetry/artifacts", "/root/.cache/pypoetry/cache"},
		},
		"Python with a list": {
			files:  map[string]string{"my app/requirements.txt": "-r requirements-base.txt", "my app/requirements-base.txt": "", "my app/requirements-dev.txt": "", "my app/docs/requirements.txt": "", "notes.txt": ""},
			image:  "python:3.13",
			says:   "Python (my app/requirements.txt names no version, so 3.13)",
			runs:   []string{"cd 'my app' && pip install -r requirements.txt -r requirements-dev.txt"},
			reads:  []string{"my app/requirements-base.txt", "my app/requirements-dev.txt", "my app/requirements.txt"},
			caches: []string{"my app/.mypy_cache"},
			shared: []string{"/root/.cache/pip"},
		},
		"Python without a lock file": {
			files: map[string]string{"pyproject.toml": "", ".python-version": "3.12\n"},
			image: "python:3.12", says: "Without a lock file, nothing is installed for Python.",
		},
		"npm with workspaces": {
			files: map[string]string{
				"package.json": `{"engines":{"node":">=22"}}`, "package-lock.json": npmLock, ".npmrc": "", "patches/x.patch": "", "a/[b]/package.json": "{}",
				"other/package.json": `{"engines":["node"]}`, "other/package-lock.json": npmLock, "node_modules/x/package.json": "broken",
			},
			image:  "node:24",
			says:   "Node.js 24 (package.json)",
			runs:   []string{"npm ci", "cd other && npm ci"},
			reads:  []string{"other/package-lock.json", "other/package.json"},
			shared: []string{"/root/.npm"},
		},
		"pnpm": {
			files:  map[string]string{"package.json": `{"packageManager":"pnpm@10.23.0+sha512.abc","scripts":{"prepare":"./tools/hooks.sh && node 'tools/more.js' || true","test":"tools/test.sh"}}`, "tools/hooks.sh": "", "tools/more.js": "", "tools/test.sh": "", "pnpm-lock.yaml": pnpmLock, "pnpm-workspace.yaml": "", "a/package.json": "{}", ".nvmrc": "v26.1.0\n"},
			image:  "node:26.1.0",
			says:   "Node.js 26.1.0 (.nvmrc)",
			runs:   []string{"npm install --global pnpm@10.23.0", "pnpm install --frozen-lockfile"},
			reads:  []string{"pnpm-lock.yaml", "pnpm-workspace.yaml", "a/package.json", "package.json", "tools/hooks.sh", "tools/more.js"},
			shared: []string{"/root/.local/share/pnpm/store"},
		},
		"Yarn": {
			files:  map[string]string{"package.json": "{}", "yarn.lock": "# yarn lockfile v1\n"},
			image:  "node:24",
			says:   "Node.js (package.json names no version, so 24)",
			runs:   []string{"yarn install --frozen-lockfile"},
			reads:  []string{"yarn.lock", "package.json"},
			shared: []string{"/usr/local/share/.cache/yarn"},
		},
		"Rust": {
			files:  map[string]string{"Cargo.toml": "", "Cargo.lock": "", "rust-toolchain.toml": "[toolchain]\nchannel = \"1.99.1\"\n"},
			image:  "rust:1.99.1",
			says:   "Rust 1.99.1 (rust-toolchain.toml)",
			runs:   []string{"rustup toolchain install --no-self-update"},
			reads:  []string{"rust-toolchain.toml"},
			caches: []string{"target"},
			shared: []string{"/usr/local/cargo/registry", "/usr/local/cargo/git"},
		},
		"Rust of any version": {
			files: map[string]string{"app/Cargo.toml": ""}, image: "rust:1", says: "the latest Rust (app/Cargo.toml names no version)",
			shared: []string{"/usr/local/cargo/registry", "/usr/local/cargo/git"},
		},
		"nightly Rust": {
			files: map[string]string{"Cargo.toml": "", "rust-toolchain": "nightly-2026-12-01\n"}, image: "rust:1", says: "rust-toolchain",
			runs: []string{"rustup toolchain install --no-self-update"}, reads: []string{"rust-toolchain"}, shared: []string{"/usr/local/cargo/registry", "/usr/local/cargo/git"},
		},
		"several languages": {
			files: map[string]string{
				"go.mod": "module x\ngo 1.27\n", "web/package.json": "{}", "web/package-lock.json": npmLock, "engine/pyproject.toml": "", "engine/uv.lock": uvLock,
				"native/Cargo.toml": "", "native/Cargo.lock": "",
			},
			image: severalLanguages,
			says:  "Go 1.27 (go.mod), Node.js (web/package.json names no version, so 24), Python (engine/pyproject.toml names no version, so 3.13), the latest Rust (native/Cargo.toml names no version)",
			runs: []string{
				`apt-get update -q && apt-get install -qy --no-install-recommends build-essential pkg-config python3 && mkdir -p /etc/mise && echo 'ignored_config_paths = ["/work"]' > /etc/mise/miserc.toml && mise use --global --yes go@1.27 node@24 python@3.13`,
				"curl -fsSL https://sh.rustup.rs | sh -s -- -y --no-modify-path --profile minimal --component clippy,rustfmt --default-toolchain stable && ln -s /root/.cargo/bin/* /usr/local/bin/",
				"cd web && npm ci", "pip install uv && mise reshim", "cd engine && uv sync --frozen --no-install-workspace",
			},
			reads:  []string{"engine/uv.lock", "engine/pyproject.toml"},
			caches: []string{"engine/.mypy_cache", "native/target"},
			shared: []string{"/root/go/pkg/mod", "/root/.cache/go-build", "/root/.npm", "/root/.cache/uv", "/root/.cargo/registry", "/root/.cargo/git"},
		},
		"versions for mise": {
			files: map[string]string{"package.json": "{}", "mise.toml": "[tools]\nnode = { version = \"22\" }\njq = \"latest\"\n", ".tool-versions": "tuist 4.1\nnodejs 22 # as in production\n"},
			image: "node:22", says: "Node.js 22",
		},
	} {
		f, err := recognized(t, c.files)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var runs, reads []string
		for _, in := range f.Install {
			runs = append(runs, in.Run)
			reads = in.Files
		}
		if f.Image != c.image || !strings.Contains(f.said, c.says) {
			t.Errorf("%s: the image is %s, and it says %q", name, f.Image, f.said)
		}
		if !slices.Equal(runs, c.runs) || !slices.Equal(reads, c.reads) {
			t.Errorf("%s: it installs %q with %q", name, runs, reads)
		}
		if !slices.Equal(f.Caches, c.caches) || !slices.Equal(f.Shared, c.shared) {
			t.Errorf("%s: the caches are %q, and shared %q", name, f.Caches, f.Shared)
		}
	}
}

func TestNotRecognized(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		says  string
	}{
		"nothing known":               {map[string]string{"main.c": ""}, "names an image"},
		"a test version of Xcode":     {map[string]string{"Package.swift": "", ".xcode-version": "27.0b6"}, "27.0b6"},
		"an Xcode without a number":   {map[string]string{"Package.swift": "", ".xcode-version": "latest"}, "latest"},
		"only in examples":            {map[string]string{"examples/go.mod": "go 1.27\n"}, "names an image"},
		"two versions":                {map[string]string{"package.json": "{}", ".nvmrc": "22", "web/.node-version": "24"}, "web/.node-version names 24"},
		"ranges that exclude another": {map[string]string{"a/pyproject.toml": "[project]\nrequires-python = \">=3.13\"", "b/pyproject.toml": "[project]\nrequires-python = \"<3.12\""}, "b/pyproject.toml"},
		"a name of a version":         {map[string]string{"package.json": "{}", ".nvmrc": "lts/jod"}, "lts/jod"},
		"another Python":              {map[string]string{"pyproject.toml": "", ".python-version": "pypy3.10"}, "pypy3.10"},
		"a range it cannot read":      {map[string]string{"pyproject.toml": "[project]\nrequires-python = \">=3.9,!=3.13.*\""}, "!=3.13.*"},
		"two lock files":              {map[string]string{"package.json": "{}", "package-lock.json": "{}", "yarn.lock": "# yarn lockfile v1"}, "more than one lock file"},
		"a lock file it cannot read":  {map[string]string{"package.json": "{}", "bun.lock": "{}"}, "bun.lock"},
		"a new Yarn":                  {map[string]string{"package.json": "{}", "yarn.lock": "__metadata:\n"}, "yarn.lock"},
		"two lists":                   {map[string]string{"a/requirements.txt": "", "b/requirements.txt": ""}, "different environments"},
		"two pnpm":                    {map[string]string{"a/package.json": `{"packageManager":"pnpm@9.1.0"}`, "a/pnpm-lock.yaml": "", "b/package.json": "{}", "b/pnpm-lock.yaml": ""}, "pnpm 9.1.0 and 10"},
		"broken file":                 {map[string]string{"package.json": "{"}, "package.json"},
	} {
		if f, err := recognized(t, c.files); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: got %+v and %v, want an error with %q", name, f, err, c.says)
		}
	}
}

// A project in Swift needs a Mac. One that has another language as well gets an image for that.
func TestRecognizeSwift(t *testing.T) {
	const lock, resolve = "Package.resolved", "swift package resolve --force-resolved-versions"
	for name, c := range map[string]struct {
		files map[string]string
		xcode string
		says  string
		want  []Install
	}{
		"a package": {map[string]string{"Package.swift": "", lock: "{}"}, NewestXcode, "the newest Xcode (Package.swift names no version)", []Install{{resolve, []string{lock, "Package.swift"}}}},
		"an app":    {map[string]string{"App.xcodeproj/project.pbxproj": "", ".xcode-version": "27.2\n"}, "27.2", "Xcode 27.2 (.xcode-version)", nil},
		"packages that need each other": {
			map[string]string{"App.xcodeproj/project.pbxproj": "", "a/Package.swift": "", "b/Package.swift": "", "b/Package@swift-6.swift": "", "b/" + lock: "{}", "vendor/c/Package.swift": "", "x/" + lock: "{}"}, NewestXcode, sandboxOf,
			[]Install{{"cd b && " + resolve, []string{"b/" + lock, "a/Package.swift", "b/Package.swift", "b/Package@swift-6.swift", "vendor/c/Package.swift"}}},
		},
	} {
		f, err := recognized(t, c.files)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !f.OnMac() || f.Xcode != c.xcode || f.Image != "" || !slices.Equal(f.Outside, []string{sandboxOf}) || !slices.Equal(f.Shared, []string{"~/Library/Caches/org.swift.swiftpm"}) || !strings.Contains(f.said, c.says) {
			t.Errorf("%s: %+v, and it says %q", name, f.Environment, f.said)
		}
		if !same(f.Environment, Environment{Shared: f.Shared, Install: c.want}) {
			t.Errorf("%s: it installs %q", name, f.Install)
		}
		if err := f.settle(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f, err := recognized(t, map[string]string{"go.mod": "go 1.27\n", "app/Package.swift": ""}); err != nil || f.OnMac() || f.Image != "golang:1.27" {
		t.Errorf("Go with an app beside it: %+v, %v", f, err)
	}
}

// That commands start containers is not to be seen in the files. A project that says it still has its
// environment recognized.
func TestRecognizeWithContainers(t *testing.T) {
	root := t.TempDir()
	git(t, root, "init", "--quiet")
	write(t, root, map[string]string{"package.json": "{}", FileName: "[environment]\ncontainers = true\n"})
	p, err := Find(root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := p.Files()
	if err != nil {
		t.Fatal(err)
	}
	if p.Environment.Known() {
		t.Error("it names an environment")
	}
	if _, err := p.Recognize(files); err != nil || !p.Environment.Containers || p.Environment.Image == "" {
		t.Errorf("recognized: %+v, %v", p.Environment, err)
	}
}

// What tugg init writes gives the same environment as what was recognized.
func TestDescribe(t *testing.T) {
	root := t.TempDir()
	git(t, root, "init", "--quiet")
	write(t, root, map[string]string{
		"package.json": "{}", "package-lock.json": "{}", "it's [here]/package.json": "{}", "back\\slash/pyproject.toml": "", "back\\slash/uv.lock": "", "native/Cargo.toml": "", "native/Cargo.lock": "",
	})
	p, err := Find(root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := p.Files()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Recognize(files); err != nil {
		t.Fatal(err)
	}
	for _, in := range p.Environment.Install {
		if some, err := Select(files, in.Files); err != nil || len(some) != len(in.Files) {
			t.Errorf("%q selects %+v, %v", in.Files, some, err)
		}
	}
	text, _, err := Describe(root, files)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(root, FileName), text); err != nil {
		t.Fatal(err)
	}
	written, err := Find(root)
	if err != nil {
		t.Fatalf("%v in\n%s", err, text)
	}
	if got, want := written.Environment, p.Environment; !same(got, want) {
		t.Errorf("written: %+v\nrecognized: %+v", got, want)
	}
	if err := Write(filepath.Join(root, FileName), text); err == nil {
		t.Error("a tugg.toml was overwritten")
	}
}

func same(a, b Environment) bool {
	return a.Image == b.Image && slices.Equal(a.Caches, b.Caches) && slices.Equal(a.Shared, b.Shared) &&
		slices.EqualFunc(a.Install, b.Install, func(a, b Install) bool { return a.Run == b.Run && slices.Equal(a.Files, b.Files) })
}

func TestRanges(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"Python", ">=3.12", "3.13"},
		{"Python", ">=3.13,<3.14", "3.13"},
		{"Python", ">=3.9, <3.13", "3.12"},
		{"Python", "<3.13.2,>=3.13", "3.13.1"},
		{"Python", ">=3.14", "3.14"},
		{"Python", ">=3.14.1,<4", "3.14.1"},
		{"Python", "~=3.11", "3.13"},
		{"Python", "~=3.11.4", "3.11"},
		{"Python", "==3.12.*", "3.12"},
		{"Python", "==3.12.4", "3.12.4"},
		{"Python", "^3.10", "3.13"},
		{"Python", ">3.13", ""},
		{"Python", "<=3.12.4", "3.12.4"},
		{"Python", ">=3.12,<3.12", ""},
		{"Node.js", ">=18", "24"},
		{"Node.js", ">= 18.17 < 23", "22"},
		{"Node.js", "^20.1.0", "20"},
		{"Node.js", "~20.11.0", "20.11"},
		{"Node.js", "20.x", "20"},
		{"Node.js", "22", "22"},
		{"Node.js", "v22.3.0", "22.3.0"},
		{"Node.js", "18 || 20 || >=22", "24"},
		{"Node.js", "18.x || 20.x", "20"},
		{"Node.js", "20 - 22", "22"},
		{"Node.js", ">=26", "26"},
		{"Node.js", "*", "24"},
		{"Node.js", "<=22", "22"},
		{"Node.js", ">22", "24"},
		{"Node.js", ">24", "25"},
		{"Node.js", "lts", ""},
	} {
		parse := parseNodeRange
		if c.name == "Python" {
			parse = parsePythonRange
		}
		got := ""
		if l, err := choose(c.name, "file", []demand{{"file", c.text}}, parse); err == nil {
			got = l.version.String()
		}
		if got != c.want {
			t.Errorf("%s %q gives %q, want %q", c.name, c.text, got, c.want)
		}
	}
}
