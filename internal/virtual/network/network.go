// Package network is the network of a virtual machine on a Mac. The machine is alone in it, and this program
// opens each connection that comes out of it, so the machine goes the ways of its Mac
// (docs/design/virtual-machines.md).
package network

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"

	"github.com/containers/gvisor-tap-vsock/pkg/types"
	"github.com/containers/gvisor-tap-vsock/pkg/virtualnetwork"
	"github.com/sirupsen/logrus"
)

// What is the same in the network of each machine.
const (
	Address = "5a:94:ef:e4:0c:ee" // of the machine's network card
	Machine = "192.168.127.2"
	Gateway = "192.168.127.1" // this program, which also looks up names
	Mask    = "255.255.255.0"

	subnet         = "192.168.127.0/24"
	gatewayAddress = "5a:94:ef:e4:0c:dd"
)

// A Network is that of one machine.
type Network struct {
	all    *virtualnetwork.VirtualNetwork
	closed bool
}

// New makes a network. From a closed one, nothing leaves: the machine finds no names, and only the ports at
// which it is reached through Dial can answer.
func New(closed bool) (*Network, error) {
	logrus.SetOutput(io.Discard) // it notes each connection that fails, which the machine learns anyway
	c := &types.Configuration{
		MTU: 1500, Subnet: subnet, GatewayIP: Gateway, GatewayMacAddress: gatewayAddress,
		DHCPStaticLeases: map[string]string{Machine: Address},
	}
	if closed {
		c.DNS = []types.Zone{{Name: ""}} // it is for every name, and has none
	}
	all, err := virtualnetwork.New(c)
	return &Network{all, closed}, err
}

// Serve connects the machine at the other end of a socket of datagrams, each of which is a packet. It returns
// when the socket is closed.
func (n *Network) Serve(ctx context.Context, card net.Conn) error {
	if n.closed {
		card = guarded{card}
	}
	return n.all.AcceptVfkit(ctx, card)
}

// Dial connects to a port of the machine.
func (n *Network) Dial(ctx context.Context, port int) (net.Conn, error) {
	return n.all.DialContextTCP(ctx, fmt.Sprintf("%s:%d", Machine, port))
}

// guarded is the network card of a machine that is to reach nobody. Whatever it does itself with all its
// rights, only what allowed lets through comes out of it.
type guarded struct{ net.Conn }

func (g guarded) Read(b []byte) (int, error) {
	for {
		n, err := g.Conn.Read(b)
		if err != nil || allowed(b[:n]) {
			return n, err
		}
	}
}

// allowed says whether a packet goes to the gateway and opens nothing: it asks for an address, looks up a
// name, or belongs to a connection that this program has opened, since the first packet of one from the
// machine has no acknowledgement.
func allowed(packet []byte) bool {
	const (
		ethernet, arp, ipv4 = 14, 0x0806, 0x0800
		tcp, udp            = 6, 17
		names               = 53
		acknowledges        = 1 << 4
	)
	if len(packet) < ethernet {
		return false
	}
	switch binary.BigEndian.Uint16(packet[12:]) {
	case arp:
		return true
	case ipv4:
	default:
		return false
	}
	p := packet[ethernet:]
	if len(p) < 20 || !net.IP(p[16:20]).Equal(net.ParseIP(Gateway)) {
		return false
	}
	head := int(p[0]&15) * 4
	whole := binary.BigEndian.Uint16(p[6:])&0x3fff == 0
	if head < 20 || len(p) < head+8 || !whole {
		return false
	}
	to := binary.BigEndian.Uint16(p[head+2:])
	switch p[9] {
	case udp:
		return to == names
	case tcp:
		return to == names || len(p) >= head+20 && p[head+13]&acknowledges != 0
	}
	return false
}

// Card makes the two ends of a network card: the one for the machine, and the one for Serve.
func Card() (machine *os.File, ours net.Conn, err error) {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, nil, err
	}
	const out, in = 1 << 20, 4 << 20 // bytes that can wait
	for _, one := range pair {
		syscall.CloseOnExec(one)
		if err == nil {
			err = syscall.SetsockoptInt(one, syscall.SOL_SOCKET, syscall.SO_SNDBUF, out)
		}
		if err == nil {
			err = syscall.SetsockoptInt(one, syscall.SOL_SOCKET, syscall.SO_RCVBUF, in)
		}
	}
	machine = os.NewFile(uintptr(pair[0]), "card")
	other := os.NewFile(uintptr(pair[1]), "card")
	defer other.Close() // FileConn has one of its own
	if err == nil {
		ours, err = net.FileConn(other)
	}
	if err != nil {
		machine.Close()
	}
	return machine, ours, err
}
