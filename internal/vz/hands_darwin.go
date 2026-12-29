//go:build arm64

package vz

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ebitengine/purego/objc"
)

// The recovery system can only be used by hand. What this file asks of the framework is not public, and another
// version of macOS can lack it. Only the preparation of a system needs it.

var errNoHands = errors.New("this version of macOS does not let tugg press keys in a machine")

// Keys that are not letters, as macOS numbers them.
const (
	KeyReturn  = 36
	KeyCommand = 55
	KeyShift   = 56
	KeyRight   = 124
	KeyT       = 17
)

const betweenKeys = 30 * time.Millisecond

// Press presses keys together, and releases them.
func (m *Machine) Press(codes ...uint16) error {
	var events []objc.ID
	for _, up := range []int{0, 1} {
		for i := range codes {
			code := codes[i]
			if up == 1 {
				code = codes[len(codes)-1-i]
			}
			event := alloc("_VZKeyEvent").Send(selector("initWithType:keyCode:"), up, code)
			if event == 0 {
				return errNoHands
			}
			events = append(events, event)
		}
	}
	for _, event := range events {
		ok := false
		m.on(func() {
			if !objc.Send[bool](m.it, selector("respondsToSelector:"), selector("_keyboards")) {
				return
			}
			keyboard := m.it.Send(selector("_keyboards")).Send(selector("firstObject"))
			if ok = keyboard != 0; ok {
				keyboard.Send(selector("sendKeyEvents:"), list(event))
			}
		})
		if !ok {
			return errNoHands
		}
		time.Sleep(betweenKeys)
	}
	return nil
}

// The letters of the keys from 0 on, alone and with Shift, on the keyboard of the United States, which a new
// system has.
const (
	plain   = "asdfhgzxcv\x00bqweryt123465=97-80]ou[ip\x00lj'k;\\,/nm.\x00 `"
	shifted = "ASDFHGZXCV\x00BQWERYT!@#$^%+(&_*)}OU{IP\x00LJ\"K:|<?NM>\x00\x00~"
)

// Type writes a text and presses Return.
func (m *Machine) Type(text string) error {
	for _, letter := range []byte(text) {
		var keys []uint16
		if at := strings.IndexByte(plain, letter); at >= 0 {
			keys = []uint16{uint16(at)}
		} else if at := strings.IndexByte(shifted, letter); at >= 0 {
			keys = []uint16{KeyShift, uint16(at)}
		} else {
			return fmt.Errorf("no key writes %q", letter)
		}
		if err := m.Press(keys...); err != nil {
			return err
		}
	}
	return m.Press(KeyReturn)
}

// A Screen shows what a machine shows. It listens on the network, so it has a password and is there for a short
// time only.
type Screen struct {
	m        *Machine
	server   objc.ID
	password string
}

// Screen opens one.
func (m *Machine) Screen(password string) (*Screen, error) {
	s := &Screen{m: m, password: password}
	secret := alloc("_VZVNCAuthenticationSecurityConfiguration").Send(selector("initWithPassword:"), text(password))
	if secret == 0 {
		return nil, errNoHands
	}
	m.on(func() {
		s.server = alloc("_VZVNCServer").Send(selector("initWithPort:queue:securityConfiguration:"), uint16(0), m.queue, secret)
		s.server.Send(selector("setVirtualMachine:"), m.it)
		s.server.Send(selector("start"))
	})
	if s.server == 0 {
		return nil, errNoHands
	}
	return s, nil
}

// Close ends it.
func (s *Screen) Close() {
	s.m.on(func() { s.server.Send(selector("stop")) })
}

// Light says how much of the screen is not dark, in percent.
func (s *Screen) Light() (float64, error) {
	var port uint16
	s.m.on(func() { port = objc.Send[uint16](s.server, selector("port")) })
	if port == 0 {
		return 0, errors.New("the screen is not there yet")
	}
	return look(fmt.Sprintf("127.0.0.1:%d", port), s.password)
}
