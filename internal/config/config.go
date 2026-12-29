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
	Labels []string     `toml:"labels"`
}

// Read returns what the file in a directory says about workers, by their names. Without a file, that is
// nothing.
func Read(dir string) (map[string]Worker, error) {
	path := filepath.Join(dir, FileName)
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	all, err := parse(string(text))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return all, nil
}

func parse(text string) (map[string]Worker, error) {
	var file struct {
		Worker map[string]Worker `toml:"worker"`
	}
	known, err := toml.Decode(text, &file)
	if err != nil {
		return nil, err
	}
	if unknown := known.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf(`the key %s is not known. A worker has memory, cpus and labels, and a name with dots is written like [worker."nas.example.com"]`, unknown[0])
	}
	for name, w := range file.Worker {
		if known.IsDefined("worker", name, "cpus") && w.CPUs < 1 {
			return nil, fmt.Errorf("the worker %s: cpus has to be 1 at least", name)
		}
	}
	return file.Worker, nil
}
