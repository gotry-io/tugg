// Package payload carries the runner for each kind of worker inside tugg's executable.
// "make build" puts them here.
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
var runners embed.FS

var cache sync.Map

// Runner returns the program for a system and an architecture, as Go names them.
func Runner(system, architecture string) ([]byte, error) {
	name := system + "-" + architecture
	if have, ok := cache.Load(name); ok {
		return have.([]byte), nil
	}
	packed, err := runners.ReadFile("runners/" + name + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this build of tugg has no runner for %s; build it with: make build", name)
	}
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	program, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	cache.Store(name, program)
	return program, nil
}
