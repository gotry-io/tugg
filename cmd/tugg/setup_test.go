package main

import (
	"io"
	"strings"
	"testing"
)

// Without a session of systemd, no log says why: the message has to say what to do instead.
func TestAServiceThatDoesNotStart(t *testing.T) {
	c := &command{dir: t.TempDir(), out: io.Discard, err: io.Discard}
	for name, one := range map[string]struct{ start, says string }{
		"the system refuses":     {"false", "tugg coordinator runs the coordinator in a terminal"},
		"it starts, and no more": {"true", "read-the-log shows what it says"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := c.restart(t.Context(), service{start: [][]string{{one.start}}, log: "read-the-log"})
			if err == nil || !strings.Contains(err.Error(), one.says) {
				t.Errorf("it says %v, want %q", err, one.says)
			}
		})
	}
}
