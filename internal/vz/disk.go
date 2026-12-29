package vz

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"unicode/utf16"
)

const (
	sector     = 512
	firstByte  = 1 << 20 // of the partition
	tableBytes = 128 * 128
	longest    = 36 // letters in the name of a partition
)

// NewDisk makes a disk that has one partition for a file system of Apple's, and nothing in it yet. macOS counts
// disks in the order in which it happens to find them, so a machine knows this one by the name of the partition.
// The file takes only the space of what is written to it.
func NewDisk(path, name string, size int64) error {
	letters := utf16.Encode([]rune(name))
	size -= size % firstByte
	if len(letters) == 0 || len(letters) > longest || size < 4*firstByte {
		return fmt.Errorf("a disk of %d bytes cannot have the name %q", size, name)
	}
	last := uint64(size/sector) - 1
	table := make([]byte, tableBytes)
	copy(table, []byte{0xef, 0x57, 0x34, 0x7c, 0x00, 0x00, 0xaa, 0x11, 0xaa, 0x11, 0x00, 0x30, 0x65, 0x43, 0xec, 0xac}) // Apple's file system
	copy(table[16:], identity("partition", name))
	binary.LittleEndian.PutUint64(table[32:], firstByte/sector)
	binary.LittleEndian.PutUint64(table[40:], uint64((size-firstByte)/sector)-1)
	for i, l := range letters {
		binary.LittleEndian.PutUint16(table[56+2*i:], l)
	}
	head := func(at, other, tableAt uint64) []byte {
		b := make([]byte, sector)
		copy(b, "EFI PART")
		binary.LittleEndian.PutUint32(b[8:], 1<<16) // the version
		binary.LittleEndian.PutUint32(b[12:], 92)   // the length of this
		binary.LittleEndian.PutUint64(b[24:], at)
		binary.LittleEndian.PutUint64(b[32:], other)
		binary.LittleEndian.PutUint64(b[40:], 2+tableBytes/sector) // what partitions can have
		binary.LittleEndian.PutUint64(b[48:], last-1-tableBytes/sector)
		copy(b[56:], identity("disk", name))
		binary.LittleEndian.PutUint64(b[72:], tableAt)
		binary.LittleEndian.PutUint32(b[80:], tableBytes/128)
		binary.LittleEndian.PutUint32(b[84:], 128)
		binary.LittleEndian.PutUint32(b[88:], crc32.ChecksumIEEE(table))
		binary.LittleEndian.PutUint32(b[16:], crc32.ChecksumIEEE(b[:92]))
		return b
	}
	// The first sector says to old programs that the disk is full.
	old := make([]byte, sector)
	copy(old[446:], []byte{0, 0, 2, 0, 0xee, 0xff, 0xff, 0xff, 1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	old[510], old[511] = 0x55, 0xaa
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	tableBehind := last - tableBytes/sector
	for at, b := range map[uint64][]byte{
		0:           bytes.Join([][]byte{old, head(1, last, 2), table}, nil),
		tableBehind: append(bytes.Clone(table), head(last, 1, tableBehind)...),
	} {
		_, wrong := f.WriteAt(b, int64(at)*sector)
		err = errors.Join(err, wrong)
	}
	return errors.Join(err, f.Close())
}

// identity is a number that nothing else has, as far as anybody can tell.
func identity(what, name string) []byte {
	h := sha256.New()
	_, _ = io.WriteString(h, "tugg "+what+" "+name)
	b := h.Sum(nil)[:16]
	b[7], b[8] = b[7]&0x0f|0x80, b[8]&0x3f|0x80 // the kind that is made of anything
	return b
}
