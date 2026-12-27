package pattern

import "testing"

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"Makefile", "Makefile", true},
		{"Makefile", "src/Makefile", false},
		{"src/**", "src/a.go", true},
		{"src/**", "src/a/b/c.go", true},
		{"src/**", "src", false},
		{"src/**", "source/a.go", false},
		{"src/**/*.go", "src/a.go", true},
		{"src/**/*.go", "src/x/y/a.go", true},
		{"src/**/*.go", "src/x/y/a.py", false},
		{"**/test/*.go", "a/b/test/x.go", true},
		{"**/test/*.go", "test/x.go", true},
		{"**/test/*.go", "test/a/x.go", false},
		{"**", "a/b", true},
		{"*.go", "a/b.go", false},
		{"a/**/**/b", "a/b", true},
	} {
		if got := Match(c.pattern, c.name); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

func TestValid(t *testing.T) {
	for pattern, want := range map[string]bool{
		"src/**": true, "a/*.go": true, "a": true,
		"": false, "/etc/passwd": false, "../x": false, "a/../../x": false, "a//b": false, "a/": false, "a/**b": false, "[": false,
	} {
		if got := Valid(pattern); got != want {
			t.Errorf("Valid(%q) = %v, want %v", pattern, got, want)
		}
	}
}

func TestBase(t *testing.T) {
	for pattern, want := range map[string]string{
		"dist/**": "dist", "a/b/*.go": "a/b", "**/x": ".", "program": ".", "a/b/c": "a/b",
	} {
		if got := Base(pattern); got != want {
			t.Errorf("Base(%q) = %q, want %q", pattern, got, want)
		}
	}
}
