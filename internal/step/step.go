// Package step computes identities (docs/design/steps.md): what is the same gets the same
// checksum, and what could give another result gets another one.
package step

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/gotry-io/tugg/internal/runner"
)

// version changes when the meaning of an identity does.
const version = 1

// An ID is a SHA-256 checksum in hexadecimal digits.
type ID string

// Short is long enough to name something on a worker.
func (id ID) Short() string { return string(id)[:32] }

// Base is the identity of an environment that is an image and nothing else.
func Base(image, architecture string) ID {
	return sum("image", image, architecture)
}

// Installed is the identity of an environment after one more command. The caches are not part
// of it: a command has to give the same result when they are empty.
func Installed(before ID, command string, files []runner.File) ID {
	return sum("install", before, command, inputs(files))
}

// Of is the identity of a step.
func Of(environment ID, s runner.Step) ID {
	parts := []any{"step", environment, s.Command, s.Env, s.Dir, s.Git, s.Outputs, inputs(s.Files)}
	if len(s.Outside) > 0 { // a step that has none, as in a container, keeps the identity it has without
		parts = append(parts, s.Outside)
	}
	if s.Containers {
		parts = append(parts, "containers")
	}
	return sum(parts...)
}

func inputs(files []runner.File) []runner.File {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b runner.File) int { return cmp.Compare(a.Path, b.Path) })
	return sorted
}

func sum(parts ...any) ID {
	h := sha256.New()
	// JSON keeps the parts apart, whatever they contain.
	if err := json.NewEncoder(h).Encode(append([]any{version}, parts...)); err != nil {
		panic(err) // these types can always be encoded
	}
	return ID(hex.EncodeToString(h.Sum(nil)))
}
