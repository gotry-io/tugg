// Package pattern matches the paths of a project against the patterns of tugg.toml.
package pattern

import (
	"path"
	"strings"
)

// Match says whether a path fits a pattern. Both use slashes. A star stands for any part of
// one name, and ** for any number of directories.
func Match(pattern, name string) bool {
	return match(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func match(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for len(pattern) > 1 && pattern[1] == "**" {
				pattern = pattern[1:]
			}
			if len(pattern) == 1 {
				return len(name) > 0
			}
			for i := range name {
				if match(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], name[0]); err != nil || !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}

// Valid says whether a pattern is well formed and stays inside the project.
func Valid(pattern string) bool {
	if pattern == "" || path.IsAbs(pattern) || path.Clean(pattern) != pattern {
		return false
	}
	for part := range strings.SplitSeq(pattern, "/") {
		if part == ".." || part != "**" && strings.Contains(part, "**") {
			return false
		}
		if _, err := path.Match(part, ""); err != nil {
			return false
		}
	}
	return true
}

// Base is the directory below which everything lies that the pattern can match.
func Base(pattern string) string {
	parts := strings.Split(pattern, "/")
	for i, part := range parts {
		if i == len(parts)-1 || strings.ContainsAny(part, `*?[\`) {
			return path.Join(append([]string{"."}, parts[:i]...)...)
		}
	}
	return "."
}
