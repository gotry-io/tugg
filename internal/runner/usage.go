package runner

import "time"

// A meter measures what a step uses.
type meter struct {
	cage   cage
	before time.Duration // processor time that others had used
	held   int64
}

func newMeter(c cage) (*meter, error) {
	used, _, err := c.use()
	return &meter{cage: c, before: used}, err
}

func (m *meter) look() (processor time.Duration) {
	processor, held, err := m.cage.use()
	if err != nil {
		return 0
	}
	m.held = max(m.held, held)
	return processor - m.before
}

func (m *meter) result(took time.Duration) Usage {
	return Usage{Duration: took, Processor: m.look(), Held: m.held}
}
