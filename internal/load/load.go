// Package load reads how much of a machine is free at this moment, whoever uses the rest
// (docs/design/assignment.md).
package load

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
)

// A Load is what is free on a machine. On a Mac, containers run in a virtual machine with
// memory of its own, so for them Available is not known there.
type Load struct {
	Processors int     `json:"processors,omitempty"` // that the machine has; zero if nothing is known
	Idle       float64 `json:"idle,omitempty"`       // of them
	Available  int64   `json:"available,omitempty"`  // memory; zero if it is not known
}

// Script writes one line for Parse. It has no single quotes, because it travels inside them.
const Script = `if [ -r /proc/stat ]; then a=$(head -n 1 /proc/stat); sleep 0.5; ` +
	`echo linux $(grep -c ^processor /proc/cpuinfo) $(grep MemAvailable /proc/meminfo) $a $(head -n 1 /proc/stat); ` +
	`else echo mac $(sysctl -n hw.ncpu) $(top -l 2 -s 0 -n 0 | grep "CPU usage" | tail -n 1); fi`

// MacScript is for steps that run on a Mac itself. The kernel says how much of the memory it could
// give to programs, in percent.
const MacScript = `echo mac-itself $(sysctl -n hw.ncpu kern.memorystatus_level hw.memsize) $(top -l 2 -s 0 -n 0 | grep "CPU usage" | tail -n 1)`

// Here reads the load of this machine.
func Here(ctx context.Context) (Load, error) {
	out, err := exec.CommandContext(ctx, "sh", "-c", Script).Output()
	return Parse(string(out)), err
}

// Parse reads the line. A machine that says something else is one of which nothing is known.
func Parse(line string) Load {
	f := strings.Fields(line)
	if len(f) < 3 {
		return Load{}
	}
	n, err := strconv.Atoi(f[1])
	if err != nil || n < 1 {
		return Load{}
	}
	l := Load{Processors: n}
	switch f[0] {
	case "linux":
		// MemAvailable: 123 kB cpu 1 2 3 4 5 6 7 8 9 10 cpu 1 2 3 4 5 6 7 8 9 10
		if f[2] == "MemAvailable:" && len(f) > 4 {
			if kb, err := strconv.ParseInt(f[3], 10, 64); err == nil {
				l.Available = kb << 10
			}
			f = f[5:]
		} else {
			f = f[2:]
		}
		idle, ok := between(f)
		if !ok {
			return Load{}
		}
		l.Idle = idle * float64(n)
	case "mac-itself":
		if len(f) < 5 {
			return Load{}
		}
		percent, err1 := strconv.ParseInt(f[2], 10, 64)
		memory, err2 := strconv.ParseInt(f[3], 10, 64)
		if err1 != nil || err2 != nil || percent < 0 || percent > 100 {
			return Load{}
		}
		l.Available = memory / 100 * percent
		fallthrough
	case "mac":
		// CPU usage: 3.44% user, 5.12% sys, 91.42% idle
		if f[len(f)-1] != "idle" {
			return Load{}
		}
		percent, err := strconv.ParseFloat(strings.TrimSuffix(f[len(f)-2], "%"), 64)
		if err != nil {
			return Load{}
		}
		l.Idle = percent / 100 * float64(n)
	default:
		return Load{}
	}
	return l
}

// between compares two readings of what the processors have done since the machine started:
// user, nice, system, idle, waiting for a disk, interrupts, soft interrupts, stolen, and two
// that are part of the first.
func between(f []string) (idle float64, ok bool) {
	if len(f) < 2 || len(f)%2 != 0 || f[0] != "cpu" || f[len(f)/2] != "cpu" {
		return 0, false
	}
	first, second := f[1:len(f)/2], f[len(f)/2+1:]
	var all, free int64
	for i := range min(8, len(first)) {
		a, err := strconv.ParseInt(first[i], 10, 64)
		if err != nil {
			return 0, false
		}
		b, err := strconv.ParseInt(second[i], 10, 64)
		if err != nil {
			return 0, false
		}
		all += b - a
		if i == 3 || i == 4 {
			free += b - a
		}
	}
	if all <= 0 {
		return 0, false
	}
	return float64(free) / float64(all), true
}
