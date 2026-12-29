//go:build darwin && arm64

package machine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/gotry-io/tugg/internal/vz"
)

// A move is one of those with which a person turns off the protection in the recovery system.
type move struct {
	what        string  // is on the screen
	least, most float64 // of it that is not dark, in percent, if that shows when it is there
	wait        time.Duration
	press       []uint16
	kind        string // is typed, and then Return
}

// The first screen is dark but for the icons of the disk and the options. The languages come on a white one.
// After that, the screens look too much alike, so there is only time to wait.
func moves(password string) []move {
	return []move{
		{what: "the choice of what to start", least: 1, most: 3, wait: 2 * time.Second, press: []uint16{vz.KeyRight}},
		{what: "the choice of what to start", wait: time.Second, press: []uint16{vz.KeyRight}},
		{what: "the options", wait: time.Second, press: []uint16{vz.KeyReturn}},
		{what: "the choice of a language", least: 95, most: 100, wait: 3 * time.Second, press: []uint16{vz.KeyReturn}},
		{what: "the tools", wait: 9 * time.Second, press: []uint16{vz.KeyCommand, vz.KeyShift, vz.KeyT}},
		{what: "the terminal", wait: 6 * time.Second, kind: "csrutil disable"},
		{what: "the question whether to go on", wait: 5 * time.Second, kind: "y"},
		{what: "the question for the password", wait: 4 * time.Second, kind: password},
		{what: "the terminal", wait: 12 * time.Second, kind: "halt"},
	}
}

const (
	screenTime = 4 * time.Minute // for a screen that can be recognized. The first start of this system takes over a minute
	haltTime   = time.Minute
)

// turnOff starts the recovery system of a machine and turns off System Integrity Protection there. Whether that has
// succeeded shows only in the system itself. A later try takes more time.
func turnOff(ctx context.Context, c vz.Config, password string, try int, say sayer) error {
	g, err := start(ctx, c, false, (*vz.Machine).StartRecovery)
	if err != nil {
		return err
	}
	defer g.cut()
	if err := g.pause(2 * time.Second); err != nil {
		return err
	}
	screen, err := g.vm.Screen(rand.Text()[:8]) // VNC takes no more
	if err != nil {
		return err
	}
	open := true
	leave := func() {
		if open {
			screen.Close()
		}
		open = false
	}
	defer leave()
	all := moves(password)
	for i, one := range all {
		say(true, "Turning off its protection: %d of %d", i+1, len(all))
		if one.most > 0 {
			if err := g.recognize(screen, one); err != nil {
				return err
			}
		}
		if err := g.pause(time.Duration(try) * one.wait); err != nil {
			return err
		}
		if i == len(all)-1 {
			leave()
		}
		if len(one.press) > 0 {
			err = g.vm.Press(one.press...)
		} else {
			err = g.vm.Type(one.kind)
		}
		if err != nil {
			return err
		}
	}
	select {
	case <-g.off:
	case <-time.After(haltTime): // the next start shows what has come of it
	}
	return context.Cause(ctx)
}

func (r *running) pause(d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-r.ctx.Done():
		return context.Cause(r.ctx)
	}
}

func (r *running) recognize(screen *vz.Screen, one move) error {
	light, err := 0.0, errors.New("nobody has looked")
	for until := time.Now().Add(screenTime); time.Now().Before(until); {
		if light, err = screen.Light(); err == nil && light >= one.least && light <= one.most {
			return nil
		}
		if err := r.pause(time.Second); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%s did not appear in its recovery system. The last screen was %.0f%% light", one.what, light)
}
