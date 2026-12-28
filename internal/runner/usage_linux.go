package runner

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cgroup is where a container finds what the kernel counts for it. There are two versions of
// this. In the first, which network storage devices still have, each kind of count has a
// directory of its own.
const cgroup = "/sys/fs/cgroup/"

var first = sync.OnceValue(func() bool {
	_, err := os.Stat(cgroup + "memory/memory.usage_in_bytes")
	return err == nil
})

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

// killedForMemory is not sure on kernels before 4.13, which do not count these processes.
//
// The kernel counts those of the containers that the step has started, too. One of them can have a limit
// of its own, and what that ends is the step's own matter. It is not, if the limit of the step was reached.
func (c *container) killedForMemory() (n int64, sure bool, err error) {
	if c.divided {
		own, err := counters("memory.events.local")
		if err != nil {
			return 0, false, err
		}
		if own["oom"] == 0 {
			events, err := counters(ownGroup + "/memory.events")
			return events["oom_kill"], err == nil, err
		}
	}
	name := "memory.events"
	if first() {
		name = "memory/memory.oom_control"
	}
	events, err := counters(name)
	if err != nil {
		return 0, false, err
	}
	n, sure = events["oom_kill"]
	if !sure && !first() {
		return 0, false, fmt.Errorf("%s%s has no oom_kill", cgroup, name)
	}
	return n, sure, nil
}

func (*container) use() (processor time.Duration, held int64, err error) {
	if first() {
		return usedFirst()
	}
	times, err := counters("cpu.stat")
	if err != nil {
		return 0, 0, err
	}
	n, ok := times["usage_usec"]
	if !ok {
		return 0, 0, fmt.Errorf("%scpu.stat has no usage_usec", cgroup)
	}
	current, err := counter("memory.current")
	if err != nil {
		return 0, 0, err
	}
	stat, err := counters("memory.stat")
	if err != nil {
		return 0, 0, err
	}
	swapped, _ := counter("memory.swap.current") // not every kernel counts it
	// Files that exist only in memory count.
	return time.Duration(n) * time.Microsecond, current + swapped - stat["file"] + stat["shmem"] - stat["slab_reclaimable"], nil
}

func usedFirst() (processor time.Duration, held int64, err error) {
	n, err := counter("cpuacct/cpuacct.usage")
	if err != nil {
		return 0, 0, err
	}
	stat, err := counters("memory/memory.stat")
	return time.Duration(n), stat["total_rss"] + stat["total_shmem"] + stat["total_swap"], err
}
