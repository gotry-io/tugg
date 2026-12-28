package load

import (
	"math"
	"testing"
)

func TestParse(t *testing.T) {
	for line, want := range map[string]Load{
		"mac 10 CPU usage: 3.44% user, 6.56% sys, 90.0% idle":                                          {10, 9, 0},
		"linux 4 MemAvailable: 2048 kB cpu 100 0 50 1000 50 0 0 0 0 0 cpu 150 0 50 1100 100 0 0 0 0 0": {4, 3, 2 << 20},
		"linux 4 cpu 100 0 50 1000 50 0 0 0 0 0 cpu 200 0 50 1100 50 0 0 0 0 0":                        {4, 2, 0},
		"linux 2 MemAvailable: 1 kB cpu 1 1 1 1 cpu 1 1 1 1":                                           {},
		"linux 2 MemAvailable: 1 kB cpu 1 1 1":                                                         {},
		"mac-itself 8 47 17179869184 CPU usage: 3.44% user, 6.56% sys, 25.0% idle":                     {8, 2, 17179869184 / 100 * 47},
		"mac-itself 8 CPU usage: 3.44% user, 6.56% sys, 25.0% idle":                                    {},
		"mac 10":       {},
		"mac 10 CPU x": {},
		"mac x CPU usage: 3.44% user, 6.56% sys, 90.0% idle": {},
		"":                           {},
		"sh: something is not found": {},
	} {
		if got := Parse(line); got.Processors != want.Processors || math.Abs(got.Idle-want.Idle) > 0.001 || got.Available != want.Available {
			t.Errorf("%q: got %+v, want %+v", line, got, want)
		}
	}
}

func TestHere(t *testing.T) {
	l, err := Here(t.Context())
	if err != nil || l.Processors < 1 || l.Idle < 0 || l.Idle > float64(l.Processors) {
		t.Errorf("this machine: %+v, %v", l, err)
	}
}
