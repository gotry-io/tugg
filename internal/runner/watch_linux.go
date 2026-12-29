package runner

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"syscall"
	"unsafe"
)

// maxNames bounds the list of names a step has looked up.
const maxNames = 100

// watch looks at the network cards. What a step sends to itself does not pass them. A Docker of its own
// has one for its containers. What they send to others passes that of the step as well.
func (*container) watch(step Step, first func(Network)) func() Network {
	w := &watcher{first: first}
	w.mu.Lock()
	defer w.mu.Unlock()
	cards, err := net.Interfaces()
	if err != nil {
		w.seen.Unwatched = err.Error()
	}
	for _, card := range cards {
		if card.Flags&net.FlagLoopback != 0 || card.Flags&net.FlagUp == 0 || card.Name == ownBridge {
			continue
		}
		fd, err := listen(card.Index)
		if err != nil {
			w.seen.Unwatched = fmt.Sprintf("%s: %v", card.Name, err)
			continue
		}
		go w.read(fd)
		if step.Containers {
			w.seen.Unwatched = "it had all rights, also that to send without being noticed"
		}
	}
	if w.seen.Unwatched != "" {
		first(w.seen)
	}
	return func() Network {
		w.mu.Lock()
		defer w.mu.Unlock()
		seen := w.seen
		seen.Names = slices.Clone(seen.Names)
		return seen
	}
}

type watcher struct {
	mu    sync.Mutex
	seen  Network
	first func(Network)
}

// listen opens a socket that gets the packets leaving by a card.
func listen(card int) (int, error) {
	// Without a protocol, the socket gets nothing until it is bound. By then the filter is there.
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	const (
		packetType = 0xfffff000 + 4 // SKF_AD_OFF + SKF_AD_PKTTYPE
		enough     = 512            // bytes of a packet: its headers and a name that is looked up
	)
	filter := []syscall.SockFilter{
		{Code: syscall.BPF_LD | syscall.BPF_B | syscall.BPF_ABS, K: packetType},
		{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, K: syscall.PACKET_OUTGOING, Jt: 0, Jf: 1},
		{Code: syscall.BPF_RET | syscall.BPF_K, K: enough},
		{Code: syscall.BPF_RET | syscall.BPF_K, K: 0},
	}
	program := syscall.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if _, _, errno := syscall.Syscall6(syscall.SYS_SETSOCKOPT, uintptr(fd), syscall.SOL_SOCKET, syscall.SO_ATTACH_FILTER,
		uintptr(unsafe.Pointer(&program)), unsafe.Sizeof(program), 0); errno != 0 {
		syscall.Close(fd)
		return -1, errno
	}
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: network(syscall.ETH_P_ALL), Ifindex: card}); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// network turns a number into the byte order of the network.
func network(n uint16) uint16 {
	return binary.NativeEndian.Uint16(binary.BigEndian.AppendUint16(nil, n))
}

func (w *watcher) read(fd int) {
	b := make([]byte, 2048)
	for {
		n, from, err := syscall.Recvfrom(fd, b, 0)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			w.mu.Lock()
			w.seen.Unwatched = err.Error()
			w.mu.Unlock()
			return
		}
		if ll, ok := from.(*syscall.SockaddrLinklayer); ok {
			w.packet(network(ll.Protocol), b[:n])
		}
	}
}

func (w *watcher) packet(kind uint16, b []byte) {
	to, name, ok := sent(kind, b)
	if !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen.Packets++
	if w.seen.Packets == 1 {
		w.seen.First = to
		w.first(w.seen)
	}
	if name != "" && len(w.seen.Names) < maxNames && !slices.Contains(w.seen.Names, name) {
		w.seen.Names = append(w.seen.Names, name)
	}
}
