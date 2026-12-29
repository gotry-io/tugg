package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// A step in a machine of its own has two runners. The Mac receives it like any other worker, and passes it on
// into the machine. What the runner there has recorded comes back the same way, and counts when it is at the
// places on the Mac. These functions are the part of the Mac.

// Read finds the step at these places.
func Read(p Places) (step Step, err error) {
	if err := readJSON(p.step(), &step); err != nil {
		return step, fmt.Errorf("there is no step to run: %w", err)
	}
	return step, step.Validate()
}

// Claim fails if an attempt has begun here before. An attempt is one run, and whoever starts it again does not
// get another.
func Claim(p Places) error {
	started, err := os.OpenFile(p.started(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("this attempt cannot be started: %w", err)
	}
	return started.Close()
}

// Damaged names the checksums of a step whose contents are missing or wrong.
func Damaged(p Places, step Step) (all []string, err error) {
	seen := map[string]bool{}
	for _, f := range step.Files {
		if f.Link != "" || seen[f.Sum] {
			continue
		}
		seen[f.Sum] = true
		r, err := os.Open(p.blob(f.Sum))
		if errors.Is(err, os.ErrNotExist) {
			all = append(all, f.Sum)
			continue
		}
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		_, err = io.Copy(h, r)
		r.Close()
		if err != nil {
			return nil, err
		}
		if hex.EncodeToString(h.Sum(nil)) != f.Sum {
			all = append(all, f.Sum)
		}
	}
	slices.Sort(all)
	return all, nil
}

// Pass sends a step on, with the contents that are at these places. It returns the place of the runner at the
// other end.
func Pass(p Places, step Step, conn io.ReadWriter) (program string, err error) {
	program, _, _, err = Deliver(conn, step, nil, func(f File) (io.ReadCloser, error) { return os.Open(p.blob(f.Sum)) })
	return program, err
}

// Note writes down what is known of the network. From then on, the step counts as started.
func Note(p Places, n Network) error { return writeJSON(p.network(), n) }

// Record writes down how a step has ended.
func Record(p Places, end *Ending) error { return writeJSON(p.ending(), end) }

// Bring takes over what Send sends. The ending comes last, so whoever finds it finds the outputs too. It is
// nil if there is none.
func Bring(p Places, conn io.Reader) (*Ending, error) {
	if err := os.MkdirAll(p.outputs(), 0o755); err != nil {
		return nil, err
	}
	report, err := Collect(conn, func(f File, r io.Reader) error {
		sum, _, err := keep(p.outputs(), r, true)
		if err == nil && sum != f.Sum {
			err = os.Remove(filepath.Join(p.outputs(), sum)) // Collect says what is wrong
		}
		return err
	})
	if err != nil || report.Ending == nil {
		return nil, err
	}
	return report.Ending, Record(p, report.Ending)
}
