//go:build darwin && arm64

// Package mac is tugg's part on a Mac whose virtual machines it uses
// (docs/design/virtual-machines.md). It starts and ends them, makes their network, and passes
// connections on to the Docker inside.
package mac

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/macos"
)

// What starts a machine, as its makers have released and signed it. macOS demands the signature.
const (
	vfkit     = "vfkit-0.6.4"
	vfkitFrom = "https://github.com/crc-org/vfkit/releases/download/v0.6.4/vfkit"
	vfkitSum  = "0ed83fc8ca7aa708598835480dba1362406aa7cd1dab3b27464eb76327d9652d"
	fetchTime = 10 * time.Minute
)

const (
	disks    = "disk-" // begins the names of the directories from which machines start
	unused   = 14 * 24 * time.Hour
	unpacked = 4 << 30 // is more than any disk to start from has

	// noBackup is what tmutil addexclusion writes to a directory, a property list with the text
	// com.apple.backupd. It needs eleven seconds for that.
	noBackup = "bplist00_\x10\x11com.apple.backupd\x08\x00\x00\x00\x00\x00\x00\x01\x01\x00\x00\x00\x00\x00\x00\x00\x01" +
		"\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x1c"
)

// A Place is the directory of an installation of tugg on this Mac:
//
//	program-…/   this program, and what runs in the machine
//	vfkit-…      what starts a machine
//	disk-…/      Linux with Docker, from which every machine starts
//	1/ 2/ …      the machines
type Place struct{ dir string }

// Own is the place that this program is in.
func Own() (Place, error) {
	self, err := os.Executable()
	return Place{filepath.Dir(filepath.Dir(self))}, err
}

func (p Place) at(parts ...string) string { return filepath.Join(append([]string{p.dir}, parts...)...) }

// guest is the program for the machine, beside this one.
func (p Place) guest() (string, error) {
	self, err := os.Executable()
	return filepath.Join(filepath.Dir(self), "guest"), err
}

// Missing names what has to be there before a machine can start from a disk.
func (p Place) Missing(disk string) (missing []string) {
	if _, err := os.Stat(p.at(disks + disk)); err != nil {
		missing = append(missing, "disk")
	}
	if _, err := os.Stat(p.at(vfkit)); err != nil {
		missing = append(missing, "vfkit")
	}
	return missing
}

// Fetch gets vfkit.
func (p Place) Fetch() error {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTime)
	defer cancel()
	ask, err := http.NewRequestWithContext(ctx, http.MethodGet, vfkitFrom, nil)
	if err != nil {
		return err
	}
	answer, err := http.DefaultClient.Do(ask)
	if err != nil {
		return err
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", vfkitFrom, answer.Status)
	}
	to, err := os.CreateTemp(p.dir, ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(to.Name()) // unless it has got its name
	defer to.Close()
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(to, sum), answer.Body); err != nil {
		return fmt.Errorf("%s: %w", vfkitFrom, err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != vfkitSum {
		return fmt.Errorf("%s is not what tugg knows: its checksum is %s", vfkitFrom, got)
	}
	return errors.Join(to.Chmod(0o700), to.Sync(), os.Rename(to.Name(), p.at(vfkit)))
}

// Put unpacks a disk to start from, and deletes older ones. A machine that runs has a copy.
func (p Place) Put(disk string, from io.Reader) error {
	// It is made again when it is missing, and is not worth a place in the owner's backups.
	_ = unix.Setxattr(p.dir, "com.apple.metadata:com_apple_backup_excludeItem", []byte(noBackup), 0)
	to, err := os.MkdirTemp(p.dir, ".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(to)
	if err := unpack(io.LimitReader(from, unpacked), to); err != nil {
		return fmt.Errorf("the disk for virtual machines: %w", err)
	}
	if err := os.Rename(to, p.at(disks+disk)); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) { // or somebody was faster
		return err
	}
	old, err := filepath.Glob(p.at(disks + "*"))
	for _, one := range old {
		if one != p.at(disks+disk) {
			err = errors.Join(err, os.RemoveAll(one))
		}
	}
	return err
}

func unpack(from io.Reader, to string) error {
	packed, err := gzip.NewReader(from)
	if err != nil {
		return err
	}
	files := tar.NewReader(packed)
	for {
		head, err := files.Next()
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, packed) // up to its checksum
			return err
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(head.Name) || head.Typeflag != tar.TypeReg {
			return fmt.Errorf("%q does not belong there", head.Name)
		}
		f, err := os.OpenFile(filepath.Join(to, head.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, files, head.Size)
		if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
			return err
		}
	}
}

// machines lists the numbers of those that have a directory.
func (p Place) machines() (all []int, err error) {
	entries, err := os.ReadDir(p.dir)
	for _, e := range entries {
		if n, err := strconv.Atoi(e.Name()); err == nil && e.IsDir() {
			all = append(all, n)
		}
	}
	slices.Sort(all)
	return all, err
}

// tidy deletes machines that nobody has used for a while. All that they have can be made again.
func (p Place) tidy() {
	all, _ := p.machines() // if they cannot be listed now, the next time is as good
	for _, n := range all {
		m := p.Machine(n)
		if info, err := os.Stat(m.at("data")); err != nil || time.Since(info.ModTime()) < unused {
			continue
		}
		if lock, ok, err := m.take(); err == nil && ok {
			_ = os.RemoveAll(m.dir)
			lock.Close()
		}
	}
}

// Running lists the machines that run, and whose turn it is. One that is starting or ending is not among them.
func (p Place) Running() (map[int]string, error) {
	running := map[int]string{}
	all, err := p.machines()
	for _, n := range all {
		if turn, err := p.Machine(n).ask("whose"); err == nil && turn != "" {
			running[n] = turn
		}
	}
	return running, err
}

// Remove ends all machines and deletes everything of this installation.
func (p Place) Remove() error {
	all, err := p.machines()
	if err != nil {
		return err
	}
	for _, n := range all {
		if err := p.Machine(n).End(""); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(p.dir); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(p.dir)) // unless something else is there
	return nil
}

// footprint is the memory of a machine, with that of everything that it needs on the Mac. It belongs
// to a service of macOS, which is found by the disk that it has open.
func footprint(disk string) func() (int64, error) {
	var pids []int
	return func() (all int64, err error) {
		if len(pids) == 0 {
			text, err := exec.Command("/usr/sbin/lsof", "-t", "--", disk).Output()
			if err != nil {
				return 0, fmt.Errorf("looking for the machine's process: %w", err)
			}
			pids = append(pids, os.Getpid())
			for line := range strings.Lines(string(text)) {
				if pid, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
					pids = append(pids, pid)
				}
			}
		}
		for _, pid := range pids {
			one, err := macos.Footprint(pid)
			if err != nil {
				return 0, err
			}
			all += one
		}
		return all, nil
	}
}
