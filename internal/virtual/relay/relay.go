// Package relay is what the two ends of the socket between a Mac and its virtual machine have in
// common (docs/design/virtual-machines.md, Connecting).
package relay

import (
	"encoding/binary"
	"errors"
	"io"
)

// The ports of the socket.
const (
	PortDocker  = 1024 // of the machine: its Docker, through Pass
	PortControl = 1025 // of the Mac: the machine calls when its Docker is ready, and then gets lines, each of which it answers
)

// block is the most that is sent at once.
const block = 64 << 10

// A Plain connection can end in one direction and go on in the other.
type Plain interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// Pass connects two connections until both directions have ended, and closes them. On the second one,
// what is sent has the form of blocks with their lengths. An empty one is the end of its direction,
// because what lies between does not pass on that only one direction was closed.
func Pass(plain Plain, blocks io.ReadWriteCloser) {
	both := make(chan struct{})
	closeAll := func() { plain.Close(); blocks.Close() }
	go func() {
		defer close(both)
		if send(blocks, plain) != nil {
			closeAll()
		}
	}()
	if receive(plain, blocks) != nil {
		closeAll()
	}
	<-both
	closeAll()
}

func send(to io.Writer, from io.Reader) error {
	b := make([]byte, 4+block)
	for {
		n, err := from.Read(b[4:])
		if n > 0 {
			binary.BigEndian.PutUint32(b, uint32(n))
			if _, err := to.Write(b[:4+n]); err != nil {
				return err
			}
		}
		if err != nil {
			_, end := to.Write(make([]byte, 4))
			if errors.Is(err, io.EOF) {
				return end
			}
			return err
		}
	}
}

func receive(to Plain, from io.Reader) error {
	head, buffer := make([]byte, 4), make([]byte, block)
	for {
		if _, err := io.ReadFull(from, head); err != nil {
			return err // without the empty block, the other side is gone
		}
		n := binary.BigEndian.Uint32(head)
		if n == 0 {
			return to.CloseWrite()
		}
		if n > block {
			return errors.New("this is not a block")
		}
		if _, err := io.ReadFull(from, buffer[:n]); err != nil {
			return err
		}
		if _, err := to.Write(buffer[:n]); err != nil {
			return err
		}
	}
}
