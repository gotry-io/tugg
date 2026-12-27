package runner

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// cgroup is where a container finds what the kernel counts for it.
const cgroup = "/sys/fs/cgroup/"

// counters reads a file of lines with a name and a number.
func counters(name string) (map[string]int64, error) {
	b, err := os.ReadFile(cgroup + name)
	if err != nil {
		return nil, err
	}
	all := map[string]int64{}
	for line := range strings.Lines(string(b)) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				all[key] = n
			}
		}
	}
	return all, nil
}

func counter(name string) (int64, error) {
	b, err := os.ReadFile(cgroup + name)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

func killedForMemory() (int64, error) {
	events, err := counters("memory.events")
	if err != nil {
		return 0, err
	}
	n, ok := events["oom_kill"]
	if !ok {
		return 0, fmt.Errorf("%smemory.events has no oom_kill", cgroup)
	}
	return n, nil
}

func processorTime() (time.Duration, error) {
	stat, err := counters("cpu.stat")
	if err != nil {
		return 0, err
	}
	n, ok := stat["usage_usec"]
	if !ok {
		return 0, fmt.Errorf("%scpu.stat has no usage_usec", cgroup)
	}
	return time.Duration(n) * time.Microsecond, nil
}

// A meter measures what a step uses.
type meter struct {
	first, last time.Duration // processor time
	at          time.Time
	busy        []float64 // processors, between two looks
	held        int64
}

func newMeter() (*meter, error) {
	used, err := processorTime()
	return &meter{first: used, last: used, at: time.Now()}, err
}

func (m *meter) look() {
	now := time.Now()
	used, err := processorTime()
	if err != nil {
		return
	}
	if d := now.Sub(m.at); d >= interval/2 {
		m.busy = append(m.busy, float64(used-m.last)/float64(d))
		m.last, m.at = used, now
	}
	current, err := counter("memory.current")
	if err != nil {
		return
	}
	stat, err := counters("memory.stat")
	if err != nil {
		return
	}
	// The kernel gives up files it keeps in memory when it needs the space, but not those
	// that exist only in memory.
	m.held = max(m.held, current-stat["file"]+stat["shmem"]-stat["slab_reclaimable"])
}

func (m *meter) result(took time.Duration) Usage {
	m.look()
	u := Usage{Duration: took, Processor: m.last - m.first, Held: m.held}
	if used, err := processorTime(); err == nil {
		u.Processor = used - m.first
	}
	if len(m.busy) > 0 {
		slices.Sort(m.busy)
		u.Processors = m.busy[(len(m.busy)-1)*9/10]
	} else if took > 0 {
		u.Processors = float64(u.Processor) / float64(took)
	}
	u.Processors = math.Round(u.Processors*100) / 100
	u.Peak, _ = counter("memory.peak") // kernels before 5.19 do not have it
	return u
}
