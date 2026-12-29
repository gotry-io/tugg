package coordinator

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/config"
	"github.com/gotry-io/tugg/internal/ledger"
)

// readEvery is how soon a change of the owner's file reaches steps that wait or run. A new task finds it at
// once.
const readEvery = 2 * time.Second

func (c *Coordinator) wrong(err error) error {
	return fmt.Errorf("%s: %w", filepath.Join(c.Dir, config.FileName), err)
}

// said is what the owner says about each worker, by their names, and about the coordinator's computer.
func (c *Coordinator) said() (map[string]ledger.Said, config.Coordinator, error) {
	file, err := config.Read(c.Dir)
	if err != nil {
		return nil, file.Coordinator, err
	}
	all := map[string]ledger.Said{}
	for name, w := range file.Worker {
		if w.Memory > 0 && w.Memory < leastMemory {
			return nil, file.Coordinator, c.wrong(fmt.Errorf("the worker %s: memory has to be %s at least", name, megabytes(leastMemory)))
		}
		for _, label := range w.Labels {
			if err := checkWord(label); err != nil {
				return nil, file.Coordinator, c.wrong(fmt.Errorf("the worker %s: %w", name, err))
			}
		}
		all[name] = ledger.Said{Processors: w.CPUs, Memory: int64(w.Memory), Disk: int64(w.Disk), Labels: w.Labels}
	}
	return all, file.Coordinator, nil
}

// configure reads what the owner says and goes by it from now on. If any of that is wrong, everything stays
// as it was. It returns the names of which none is a worker.
func (c *Coordinator) configure() (strange []string, err error) {
	c.giving.Lock()
	defer c.giving.Unlock()
	said, itself, err := c.said()
	if err != nil {
		return nil, err
	}
	different := map[*worker]ledger.Said{}
	for _, w := range c.hosts() {
		now := said[w.Name]
		delete(said, w.Name)
		if now.Equal(w.room.given.Load().Said) {
			continue
		}
		var memory int64
		for _, one := range c.together(w) {
			memory = max(memory, one.HasMemory, one.Virtual/3*4)
		}
		if now.Processors > w.HasProcessors || now.Memory > memory {
			return nil, c.wrong(tooMuch(w.Name, w.HasProcessors, memory))
		}
		different[w] = now
	}
	c.own.state.Lock()
	c.own.limit = int64(itself.Disk)
	c.own.state.Unlock()
	for w, now := range different {
		if err := c.ledger.SetSaid(w.Name, now); err != nil {
			return nil, err
		}
		if now.Disk != w.room.given.Load().Disk {
			w.state.Lock()
			w.tidied = time.Time{}
			w.state.Unlock()
		}
		give(c.together(w), now)
	}
	if len(different) > 0 {
		c.change(true)
	}
	return slices.Sorted(maps.Keys(said)), nil
}

func tooMuch(name string, processors int, memory int64) error {
	return fmt.Errorf("steps on %s can have %d processors and %s of memory, not more", name, processors, megabytes(memory))
}

// keepConfigured lets steps that wait or run have what the owner says by now. What is wrong with that, new
// tasks and tugg status say.
func (c *Coordinator) keepConfigured() {
	for {
		select {
		case <-time.After(readEvery):
			_, _ = c.configure()
		case <-c.ctx.Done():
			return
		}
	}
}

// configProblem says what is wrong with the owner's file, for people.
func (c *Coordinator) configProblem() string {
	strange, err := c.configure()
	switch {
	case err != nil:
		return err.Error() + "\nCommands are refused until that is right."
	case len(strange) > 0:
		return fmt.Sprintf("%s names %s, which is not a worker.", filepath.Join(c.Dir, config.FileName), strings.Join(strange, " and "))
	}
	return ""
}
