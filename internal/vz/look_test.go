package vz

import (
	"bytes"
	"crypto/des"
	"encoding/binary"
	"io"
	"math/bits"
	"net"
	"strings"
	"testing"
)

// serveScreen answers one viewer as Apple's framework does: it first says that the screen has another size, and
// sends the picture in two parts. The upper quarter is light.
func serveScreen(t *testing.T, conn net.Conn, password string) {
	defer conn.Close()
	say := func(parts ...any) {
		for _, one := range parts {
			if err := binary.Write(conn, binary.BigEndian, one); err != nil {
				return
			}
		}
	}
	hear := func(n int) []byte {
		b := make([]byte, n)
		_, _ = io.ReadFull(conn, b)
		return b
	}
	say([]byte("RFB 003.008\n"))
	if got := string(hear(12)); got != "RFB 003.008\n" {
		t.Errorf("it speaks %q", got)
	}
	say([]byte{1, 2})
	hear(1)
	challenge := []byte("0123456789abcdef")
	say(challenge)
	key := make([]byte, 8)
	copy(key, password)
	for i := range key {
		key[i] = bits.Reverse8(key[i])
	}
	cipher, err := des.NewCipher(key)
	if err != nil {
		t.Error(err)
		return
	}
	proof := make([]byte, 16)
	cipher.Encrypt(proof, challenge)
	cipher.Encrypt(proof[8:], challenge[8:])
	if !bytes.Equal(hear(16), proof) {
		say(uint32(1))
		return
	}
	say(uint32(0))
	hear(1)
	say(uint16(4), uint16(4), make([]byte, 16), uint32(3), []byte("Mac"))
	hear(20 + 12)
	asked := func() (width, height uint16) {
		b := hear(10)
		return binary.BigEndian.Uint16(b[6:]), binary.BigEndian.Uint16(b[8:])
	}
	asked()
	const raw, resized = int32(0), int32(-223)
	say(uint8(0), uint8(0), uint16(1), []uint16{0, 0, 8, 8}, resized)
	if w, h := asked(); w != 8 || h != 8 {
		t.Errorf("after the size has changed, it asks for %d by %d", w, h)
	}
	say(uint8(2)) // a sound
	light := bytes.Repeat([]byte{200, 200, 200, 0}, 8*2)
	dim := bytes.Repeat([]byte{5, 5, 5, 0}, 8*6)
	say(uint8(0), uint8(0), uint16(1), []uint16{0, 0, 8, 2}, raw, light)
	say(uint8(0), uint8(0), uint16(1), []uint16{0, 2, 8, 6}, raw, dim)
	_, _ = conn.Read(make([]byte, 1)) // until the viewer has gone
}

func TestLook(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serveScreen(t, conn, "secret")
		}
	}()
	if light, err := look(l.Addr().String(), "secret"); err != nil || light != 25 {
		t.Errorf("%v percent are light, %v", light, err)
	}
	if _, err := look(l.Addr().String(), "another"); err == nil || !strings.Contains(err.Error(), "refuses the password") {
		t.Errorf("with another password: %v", err)
	}
}
