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
func (container) killedForMemory() (n int64, sure bool, err error) {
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

func (container) processorTime() (time.Duration, error) {
	if first() {
		n, err := counter("cpuacct/cpuacct.usage")
		return time.Duration(n), err
	}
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

// held leaves out the files that the kernel keeps in memory, but for those that exist only there.
func (container) held() int64 {
	if first() {
		stat, err := counters("memory/memory.stat")
		if err != nil {
			return 0
		}
		return stat["total_rss"] + stat["total_shmem"]
	}
	current, err := counter("memory.current")
	if err != nil {
		return 0
	}
	stat, err := counters("memory.stat")
	if err != nil {
		return 0
	}
	return current - stat["file"] + stat["shmem"] - stat["slab_reclaimable"]
}

func (container) peak() (n int64) {
	if first() {
		n, _ = counter("memory/memory.max_usage_in_bytes")
	} else {
		n, _ = counter("memory.peak") // kernels before 5.19 do not have it
	}
	return n
}
