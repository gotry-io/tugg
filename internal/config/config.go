// Package config reads what the owner of the machines says about them
// (docs/design/project-file.md#what-tugg-may-use).
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/gotry-io/tugg/internal/project"
)

// FileName is the file in the coordinator's directory.
const FileName = "config.toml"

// A Worker is what the owner says about one. What is zero was not said.
type Worker struct {
	Memory project.Size `toml:"memory"` // that tugg may use
	CPUs   int          `toml:"cpus"`   // that tugg may use
	Disk   project.Size `toml:"disk"`   // that tugg may fill with what it keeps
	Labels []string     `toml:"labels"`
}

// A Coordinator is what the owner says about the coordinator's own computer.
type Coordinator struct {
	Disk project.Size `toml:"disk"` // that it may fill with files, logs and records
}

// A File is everything that the owner says.
type File struct {
	Worker      map[string]Worker `toml:"worker"` // by their names
	Coordinator Coordinator       `toml:"coordinator"`
}

const leastDisk = 1 << 30

// Read returns what the file in a directory says. Without a file, that is nothing.
func Read(dir string) (File, error) {
	path := filepath.Join(dir, FileName)
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return File{}, nil
	}
	if err != nil {
		return File{}, err
	}
	file, err := parse(string(text))
	if err != nil {
		return File{}, fmt.Errorf("%s: %w", path, err)
	}
	return file, nil
}

func parse(text string) (file File, err error) {
	known, err := toml.Decode(text, &file)
	if err != nil {
		return file, err
	}
	if unknown := known.Undecoded(); len(unknown) > 0 {
		return file, fmt.Errorf(`the key %s is not known. A worker has memory, cpus, disk and labels, and the coordinator has disk. A name with dots is written like [worker."nas.example.com"]`, unknown[0])
	}
	for name, w := range file.Worker {
		if known.IsDefined("worker", name, "cpus") && w.CPUs < 1 {
			return file, fmt.Errorf("the worker %s: cpus has to be 1 at least", name)
		}
		if known.IsDefined("worker", name, "disk") && w.Disk < leastDisk {
			return file, fmt.Errorf("the worker %s: disk has to be 1GB at least", name)
		}
	}
	if known.IsDefined("coordinator", "disk") && file.Coordinator.Disk < leastDisk {
		return file, errors.New("the coordinator: disk has to be 1GB at least")
	}
	return file, nil
}
