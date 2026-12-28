package runner

import (
	"math"
	"slices"
	"time"
)

// A meter measures what a step uses.
type meter struct {
	cage        cage
	first, last time.Duration // processor time
	at          time.Time
	busy        []float64 // processors, between two looks
	held        int64
}

func newMeter(c cage) (*meter, error) {
	used, err := c.processorTime()
	return &meter{cage: c, first: used, last: used, at: time.Now()}, err
}

func (m *meter) look() {
	now := time.Now()
	used, err := m.cage.processorTime()
	if err != nil {
		return
	}
	if d := now.Sub(m.at); d >= interval/2 {
		m.busy = append(m.busy, float64(used-m.last)/float64(d))
		m.last, m.at = used, now
	}
	m.held = max(m.held, m.cage.held())
}

func (m *meter) result(took time.Duration) Usage {
	m.look()
	u := Usage{Duration: took, Processor: m.last - m.first, Held: m.held}
	if used, err := m.cage.processorTime(); err == nil {
		u.Processor = used - m.first
	}
	if len(m.busy) > 0 {
		slices.Sort(m.busy)
		u.Processors = m.busy[(len(m.busy)-1)*9/10]
	} else if took > 0 {
		u.Processors = float64(u.Processor) / float64(took)
	}
	u.Processors = math.Round(u.Processors*100) / 100
	u.Peak = m.cage.peak()
	return u
}
