//go:build darwin && arm64

package mac

import (
	"encoding/binary"
	"errors"
)

func failed(err error) Answer {
	a := Answer{Problem: err.Error()}
	for kind, one := range kinds {
		if errors.Is(err, one) {
			a.Kind = kind
		}
	}
	return a
}

func frame(kind byte, text []byte) []byte {
	b := make([]byte, frameHead, frameHead+len(text))
	b[0] = kind
	binary.BigEndian.PutUint32(b[1:], uint32(len(text)))
	return append(b, text...)
}

// whole is the length of the frames that are in b completely.
func whole(b []byte) (n int) {
	for len(b)-n >= frameHead {
		next := n + frameHead + int(binary.BigEndian.Uint32(b[n+1:]))
		if next > len(b) {
			break
		}
		n = next
	}
	return n
}
