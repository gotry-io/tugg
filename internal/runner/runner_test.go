package runner

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSucceeded(t *testing.T) {
	if !(&Ending{}).Succeeded() || !(&Ending{Network: Network{Packets: 3}}).Succeeded() {
		t.Error("exit code 0 and nothing else is a success")
	}
	for _, e := range []Ending{
		{Exit: 1}, {Problem: "x"}, {Limit: Time}, {Limit: Disk}, {Memory: 1}, {Missing: []string{"x"}}, {Damaged: []string{"x"}},
	} {
		if e.Succeeded() {
			t.Errorf("%+v counts as a success", e)
		}
	}
}

func TestLogKeepsBothEnds(t *testing.T) {
	const limit = 200 << 10
	for name, line := range map[string]string{"short lines": "%d\n", "long lines": "%d" + strings.Repeat("x", 1000) + "\n"} {
		var out, errOut bytes.Buffer
		l := newLog(&out, &errOut, limit)
		const lines = 50000
		for i := range lines {
			to := &out
			if i%10 == 9 {
				to = &errOut
			}
			l.write(to, fmt.Appendf(nil, line, i))
		}
		live := out.Len() + errOut.Len()
		l.finish()
		total := out.Len() + errOut.Len()
		if live > limit/2+2000 || total > limit+3000 || total < live+1000 {
			t.Errorf("%s: %d bytes were shown while the command ran, and %d in all; the limit is %d", name, live, total, limit)
		}
		if !strings.HasPrefix(out.String(), "0") || !strings.HasSuffix(out.String(), fmt.Sprintf(line, lines-2)) || !strings.HasSuffix(errOut.String(), fmt.Sprintf(line, lines-1)) {
			t.Errorf("%s: the beginning or the end is missing", name)
		}
		if !strings.Contains(errOut.String(), "of the log are left out here") {
			t.Errorf("%s: nothing says that a part is missing", name)
		}
	}
}

func TestLogBelowItsLimitIsWhole(t *testing.T) {
	var out bytes.Buffer
	l := newLog(&out, &out, 100<<10)
	var want strings.Builder
	for i := range 1000 {
		line := fmt.Sprintf("line %d\n", i)
		want.WriteString(line)
		l.write(&out, []byte(line))
	}
	l.finish()
	if out.String() != want.String() {
		t.Errorf("%d bytes became %d", want.Len(), out.Len())
	}
}

func TestLookUp(t *testing.T) {
	etc := t.TempDir()
	if a, err := lookUpIn(etc, ""); err != nil || a.uid != 0 || a.gid != 0 {
		t.Errorf("an image without /etc/passwd: %+v, %v", a, err)
	}
	for name, text := range map[string]string{
		"passwd": "root:x:0:0:root:/root:/bin/sh\napp:x:1000:1001:App:/srv/app:/bin/sh\nbad:x:y:z::/:\n# note\n",
		"group":  "root:x:0:\napp:x:1001:\nextra:x:2000:other,app\nvideo:x:44:application\n",
	} {
		if err := os.WriteFile(filepath.Join(etc, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{
		"": "0,0 /root", "root": "0,0 /root", "app": "1000,1001,2000 /srv/app", "1000": "1000,1001,2000 /srv/app",
		"app:extra": "1000,2000 /srv/app", "app:7": "1000,7 /srv/app", "5000": "5000,0 /", "5000:app": "5000,1001 /",
	} {
		a, err := lookUpIn(etc, name)
		if got := a.String() + " " + a.home; err != nil || got != want {
			t.Errorf("%q is %s, %v; want %s", name, got, err, want)
		}
		if back, err := parseAccount(a.String()); err != nil || back.uid != a.uid || back.gid != a.gid || !slices.Equal(back.groups, a.groups) {
			t.Errorf("%s is read as %+v, %v", a, back, err)
		}
	}
	for _, name := range []string{"unknown", "bad", "app:unknown", "-1", ":unknown"} {
		if a, err := lookUpIn(etc, name); err == nil {
			t.Errorf("%q is %+v", name, a)
		}
	}
}

func TestSent(t *testing.T) {
	question := append([]byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}, "\x04tugg\x07example\x03com\x00\x00\x01\x00\x01"...)
	ip4 := func(proto byte, rest ...byte) []byte {
		return append([]byte{0x45, 8: 64, 9: proto, 16: 192, 0, 2, 1}, rest...)
	}
	ip6 := func(next byte, rest ...byte) []byte {
		return append([]byte{0x60, 6: next, 24: 0x20, 25: 0x01, 26: 0x0d, 27: 0xb8, 39: 1}, rest...)
	}
	udp := func(port byte, rest ...byte) []byte { return append([]byte{0, 9, 0, port, 0, 0, 0, 0}, rest...) }
	for _, c := range []struct {
		what     string
		kind     uint16
		packet   []byte
		to, name string
		ok       bool
	}{
		{"TCP", kindIPv4, ip4(6, 1, 2, 3), "192.0.2.1", "", true},
		{"a name", kindIPv4, ip4(17, udp(53, question...)...), "192.0.2.1", "tugg.example.com", true},
		{"a name over IPv6", kindIPv6, ip6(17, udp(53, question...)...), "2001:db8::1", "tugg.example.com", true},
		{"other UDP", kindIPv4, ip4(17, udp(99, question...)...), "192.0.2.1", "", true},
		{"half a name", kindIPv4, ip4(17, udp(53, question[:16]...)...), "192.0.2.1", "", true},
		{"ping", kindIPv4, ip4(1, 8, 0), "192.0.2.1", "", true},
		{"ping over IPv6", kindIPv6, ip6(58, 128, 0), "2001:db8::1", "", true},
		{"looking for a neighbor", kindIPv6, ip6(58, 135, 0), "", "", false},
		{"looking for a router", kindIPv6, ip6(58, 133, 0), "", "", false},
		{"report about groups", kindIPv6, ip6(0, 58, 0, 5, 2, 0, 0, 1, 0, 143, 0), "", "", false},
		{"options and then TCP", kindIPv6, ip6(0, 6, 0, 5, 2, 0, 0, 1, 0, 1, 2), "2001:db8::1", "", true},
		{"ARP", kindARP, []byte{0, 1}, "", "", false},
		{"half a packet", kindIPv4, []byte{0x45}, "a packet of kind 0x0800", "", true},
		{"something else", 0x88cc, nil, "a packet of kind 0x88cc", "", true},
	} {
		if to, name, ok := sent(c.kind, c.packet); to != c.to || name != c.name || ok != c.ok {
			t.Errorf("%s: got %q, %q, %v; want %q, %q, %v", c.what, to, name, ok, c.to, c.name, c.ok)
		}
	}
}
