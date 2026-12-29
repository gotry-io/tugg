package vz

import (
	"bytes"
	"crypto/des"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net"
	"time"
)

const (
	lookTime = 15 * time.Second
	dark     = 12   // of 255
	widest   = 8192 // points of a screen
)

// look fetches one picture of a screen in the protocol of VNC (RFC 6143), and says how much of it is not dark, in
// percent.
func look(address, password string) (float64, error) {
	conn, err := net.DialTimeout("tcp", address, lookTime)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(lookTime)); err != nil {
		return 0, err
	}
	v := &viewer{conn: conn}
	light := v.light(password)
	return light, v.err
}

// A viewer reads and writes until something fails.
type viewer struct {
	conn net.Conn
	err  error
}

func (v *viewer) get(n int) []byte {
	b := make([]byte, n)
	if v.err == nil {
		_, v.err = io.ReadFull(v.conn, b)
	}
	return b
}

func (v *viewer) number(n int) int {
	var b [4]byte
	copy(b[4-n:], v.get(n))
	return int(binary.BigEndian.Uint32(b[:]))
}

func (v *viewer) put(b []byte) {
	if v.err == nil {
		_, v.err = v.conn.Write(b)
	}
}

func (v *viewer) fail(format string, a ...any) {
	if v.err == nil {
		v.err = fmt.Errorf("the screen: "+format, a...)
	}
}

func (v *viewer) light(password string) float64 {
	v.get(12) // the version of the server
	v.put([]byte("RFB 003.008\n"))
	const withPassword = 2
	if kinds := v.get(v.number(1)); !bytes.Contains(kinds, []byte{withPassword}) {
		v.fail("it does not ask for a password, but offers %v", kinds)
	}
	v.put([]byte{withPassword})
	v.put(v.prove(password, v.get(16)))
	if v.number(4) != 0 {
		v.fail("it refuses the password")
	}
	v.put([]byte{1}) // others may look too
	width, height := v.number(2), v.number(2)
	v.get(16)
	v.get(v.number(4) % (1 << 16)) // its name

	const raw, resized = 0, -223
	formats := []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0} // blue, green, red and nothing
	formats = append(formats, 2, 0, 0, 2)
	formats = binary.BigEndian.AppendUint32(formats, raw)
	formats = binary.BigEndian.AppendUint32(formats, uint32(resized&(1<<32-1)))
	v.put(formats)
	var light []bool
	left := 0
	ask := func() {
		if width == 0 || height == 0 || width > widest || height > widest {
			v.fail("it has %d by %d points", width, height)
			return
		}
		light, left = make([]bool, width*height), width*height
		b := []byte{3, 0, 0, 0, 0, 0}
		b = binary.BigEndian.AppendUint16(b, uint16(width))
		v.put(binary.BigEndian.AppendUint16(b, uint16(height)))
	}
	ask()
	for v.err == nil && left > 0 {
		switch what := v.number(1); what {
		case 0: // a part of the picture, or several
			v.get(1)
			for n := v.number(2); n > 0 && v.err == nil; n-- {
				x, y, w, h := v.number(2), v.number(2), v.number(2), v.number(2)
				switch kind := int32(v.number(4)); {
				case kind == resized:
					width, height = w, h
					ask()
				case kind != raw:
					v.fail("it answers in the format %d", kind)
				case x+w > width || y+h > height:
					v.fail("a part is outside of it")
				default:
					for row := range h {
						line := v.get(4 * w)
						for i := range w {
							light[(y+row)*width+x+i] = line[4*i+1] > dark
						}
					}
					left -= w * h
				}
			}
		case 2: // a sound
		case 3: // a text to paste
			v.get(3)
			v.get(v.number(4) % (1 << 20))
		default:
			v.fail("it says %d", what)
		}
	}
	if v.err != nil {
		return 0
	}
	n := 0
	for _, one := range light {
		if one {
			n++
		}
	}
	return 100 * float64(n) / float64(len(light))
}

// prove encrypts what the server has sent with the password, whose bits VNC takes in the other order.
func (v *viewer) prove(password string, challenge []byte) []byte {
	key := make([]byte, 8)
	copy(key, password)
	for i, b := range key {
		key[i] = bits.Reverse8(b)
	}
	cipher, err := des.NewCipher(key)
	if err != nil {
		v.err = errors.Join(v.err, err)
		return nil
	}
	proof := make([]byte, len(challenge))
	for i := 0; i < len(proof); i += cipher.BlockSize() {
		cipher.Encrypt(proof[i:], challenge[i:])
	}
	return proof
}
