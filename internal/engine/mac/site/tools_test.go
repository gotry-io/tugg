//go:build darwin && arm64

package site

import (
	"slices"
	"testing"
)

func TestTheNewestXcode(t *testing.T) {
	want := []string{"27.10", "27.2.1", "27.2", "26.4", ""}
	got := slices.Clone(want)
	slices.Sort(got)
	slices.SortFunc(got, func(a, b string) int { return Newer(b, a) })
	if !slices.Equal(got, want) {
		t.Errorf("from the newest to the oldest: %q", got)
	}
}
