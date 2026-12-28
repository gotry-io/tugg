// Package payload carries inside tugg's executable what it brings to workers: the runner for each kind of
// them, and the program that starts virtual machines on a Mac. "make build" puts them here.
package payload

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"sync"
)

//go:embed all:runners
var programs embed.FS

var cache sync.Map

// Runner returns the program for a system and an architecture, as Go names them.
func Runner(system, architecture string) ([]byte, error) { return program(system + "-" + architecture) }

// Virtual returns the program that starts virtual machines on a Mac with Apple silicon.
func Virtual() ([]byte, error) { return program("virtual") }

func program(name string) ([]byte, error) {
	if have, ok := cache.Load(name); ok {
		return have.([]byte), nil
	}
	packed, err := programs.ReadFile("runners/" + name + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this build of tugg lacks the program %s for its workers; build it with: make build", name)
	}
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	unpacked, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	cache.Store(name, unpacked)
	return unpacked, nil
}
