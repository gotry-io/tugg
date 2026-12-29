package network

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// packet is one from the machine with as much of its content as allowed looks at.
func packet(kind uint16, to string, protocol byte, port uint16, flags byte) []byte {
	b := make([]byte, 14+20+20)
	binary.BigEndian.PutUint16(b[12:], kind)
	p := b[14:]
	p[0], p[9] = 0x45, protocol
	copy(p[16:], net.ParseIP(to).To4())
	binary.BigEndian.PutUint16(p[22:], port)
	p[33] = flags
	return b
}

func TestWhatLeavesAClosedNetwork(t *testing.T) {
	const ip, v6, arp, syn, ack = 0x0800, 0x86dd, 0x0806, 2, 16
	fragment := packet(ip, Gateway, 6, 53, ack)
	fragment[14+6] = 0x20
	for name, c := range map[string]struct {
		packet []byte
		want   bool
	}{
		"asking for an address":           {packet(arp, Gateway, 0, 0, 0), true},
		"a name":                          {packet(ip, Gateway, 17, 53, 0), true},
		"an answer":                       {packet(ip, Gateway, 6, 40000, ack), true},
		"the beginning of an answer":      {packet(ip, Gateway, 6, 40000, syn|ack), true},
		"a connection to the gateway":     {packet(ip, Gateway, 6, 80, syn), false},
		"a connection to somebody":        {packet(ip, "192.0.2.1", 6, 443, syn), false},
		"what looks like an answer there": {packet(ip, "192.0.2.1", 6, 443, ack), false},
		"a name from somebody":            {packet(ip, "192.0.2.1", 17, 53, 0), false},
		"another service":                 {packet(ip, Gateway, 17, 123, 0), false},
		"an echo":                         {packet(ip, Gateway, 1, 0, 0), false},
		"the other protocol":              {packet(v6, Gateway, 6, 53, ack), false},
		"a part of a packet":              {fragment, false},
		"half a packet":                   {packet(ip, Gateway, 6, 53, ack)[:30], false},
		"nothing":                         {nil, false},
	} {
		if got := allowed(c.packet); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestTheCard(t *testing.T) {
	machine, ours, err := Card()
	if err != nil {
		t.Fatal(err)
	}
	defer machine.Close()
	n, err := New(true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- n.Serve(ctx, ours) }()
	go func() {
		c, err := n.Dial(ctx, 22)
		if err == nil {
			c.Close()
		}
	}()
	// The network asks who has the address of the machine.
	b := make([]byte, 1500)
	got, err := machine.Read(b)
	if err != nil || got < 42 || binary.BigEndian.Uint16(b[12:]) != 0x0806 || !net.IP(b[38:42]).Equal(net.ParseIP(Machine)) {
		t.Errorf("the machine gets %x, %v", b[:got], err)
	}
	cancel()
	ours.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the network does not end")
	}
}
