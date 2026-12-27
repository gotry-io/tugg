// Package payload carries the runner for each processor architecture inside tugg's executable.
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

// Runner returns the program for an architecture.
func Runner(architecture string) ([]byte, error) {
	if have, ok := cache.Load(architecture); ok {
		return have.([]byte), nil
	}
	packed, err := runners.ReadFile("runners/" + architecture + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this build of tugg has no runner for %s; build it with: make build", architecture)
	}
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	program, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	cache.Store(architecture, program)
	return program, nil
}
