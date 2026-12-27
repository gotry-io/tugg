package runner

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
)

const (
	kindIPv4 = 0x0800
	kindARP  = 0x0806
	kindIPv6 = 0x86dd

	protoICMP6   = 58
	protoUDP     = 17
	echoRequest6 = 128
	dns          = 53
)

// sent reads a packet that leaves. It is not ok for the messages with which the kernel finds
// its neighbors, which it sends without a step doing anything.
func sent(kind uint16, b []byte) (to, name string, ok bool) {
	var proto byte
	var rest []byte
	switch {
	case kind == kindARP:
		return "", "", false
	case kind == kindIPv4 && len(b) >= 20:
		proto, to, rest = b[9], net.IP(b[16:20]).String(), b[min(int(b[0]&15)*4, len(b)):]
	case kind == kindIPv6 && len(b) >= 40:
		proto, to, rest = b[6], net.IP(b[24:40]).String(), b[40:]
		if proto == 0 && len(rest) >= 8 { // options for every hop, as in reports about groups
			proto, rest = rest[0], rest[min(int(rest[1])*8+8, len(rest)):]
		}
		if proto == protoICMP6 && (len(rest) == 0 || rest[0] != echoRequest6) {
			return "", "", false
		}
	default:
		return fmt.Sprintf("a packet of kind %#04x", kind), "", true
	}
	if proto == protoUDP && len(rest) >= 8 && binary.BigEndian.Uint16(rest[2:]) == dns {
		name = question(rest[8:])
	}
	return to, name, true
}

// question reads the name from a request to a name server.
func question(b []byte) string {
	const header = 12
	if len(b) < header || binary.BigEndian.Uint16(b[4:]) == 0 {
		return ""
	}
	var parts []string
	for i := header; i < len(b) && b[i] != 0; {
		n := int(b[i])
		if n > 63 || i+1+n > len(b) {
			return ""
		}
		parts = append(parts, printable(b[i+1:i+1+n]))
		i += 1 + n
	}
	return strings.Join(parts, ".")
}

func printable(b []byte) string {
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return '?'
		}
		return r
	}, string(b))
}
