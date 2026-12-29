package load

import (
	"math"
	"runtime"
	"testing"
)

func TestParse(t *testing.T) {
	for line, want := range map[string]Load{
		"mac 10 CPU usage: 3.44% user, 6.56% sys, 90.0% idle":                                                                    {Processors: 10, Idle: 9},
		"linux 4 MemAvailable: 2048 kB cpu 100 0 50 1000 50 0 0 0 0 0 cpu 150 0 50 1100 100 0 0 0 0 0":                           {Processors: 4, Idle: 3, Available: 2 << 20},
		"linux 4 cpu 100 0 50 1000 50 0 0 0 0 0 cpu 200 0 50 1100 50 0 0 0 0 0":                                                  {Processors: 4, Idle: 2},
		"linux 2 MemAvailable: 1 kB cpu 1 1 1 1 cpu 1 1 1 1":                                                                     {},
		"linux 2 MemAvailable: 1 kB cpu 1 1 1":                                                                                   {},
		"mac-itself 8 47 17179869184 CPU usage: 3.44% user, 6.56% sys, 25.0% idle":                                               {Processors: 8, Idle: 2, Available: 17179869184 / 100 * 47},
		"mac-itself 8 CPU usage: 3.44% user, 6.56% sys, 25.0% idle":                                                              {},
		"mac 4 CPU usage: 3.44% user, 6.56% sys, 25.0% idle /dev/disk3s5 4096 1024 3072 25% /System/Volumes/Data 0":              {Processors: 4, Idle: 1, Disk: 4 << 20, Free: 3 << 20},
		"mac-itself 8 47 17179869184 CPU usage: 3.44% user, 6.56% sys, 25.0% idle /dev/disk3s5 4096 1024 3072 25% /Two Words 17": {Processors: 8, Idle: 2, Available: 17179869184 / 100 * 47, Disk: 4 << 20, Free: 3 << 20, Snapshots: true},
		"mac 10":       {},
		"mac 10 CPU x": {},
		"mac x CPU usage: 3.44% user, 6.56% sys, 90.0% idle": {},
		"":                           {},
		"sh: something is not found": {},
	} {
		if got := Parse(line); got.Processors != want.Processors || math.Abs(got.Idle-want.Idle) > 0.001 || got.Available != want.Available || got.Disk != want.Disk || got.Free != want.Free || got.Snapshots != want.Snapshots {
			t.Errorf("%q: got %+v, want %+v", line, got, want)
		}
	}
}

func TestHere(t *testing.T) {
	l, err := Here(t.Context())
	if err != nil || l.Processors < 1 || l.Idle < 0 || l.Idle > float64(l.Processors) || runtime.GOOS == "darwin" && (l.Free <= 0 || l.Disk < l.Free) {
		t.Errorf("this machine: %+v, %v", l, err)
	}
}
