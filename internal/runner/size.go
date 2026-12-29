package runner

import (
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"syscall"
)

// Size is what a file or a directory takes on the disk, as far as this account sees it. What shares its disk with a
// copy counts in full.
func Size(path string) (all int64) {
	seen := map[uint64]bool{} // files with more than one name
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // it has just been removed, or is not for this account
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		file, ok := info.Sys().(*syscall.Stat_t)
		if !ok || seen[file.Ino] {
			return nil
		}
		if file.Nlink > 1 && !d.IsDir() {
			seen[file.Ino] = true
		}
		all += file.Blocks * 512
		return nil
	})
	return all
}

// Weigh writes the size of each directory on a line of its own.
func Weigh(dirs []string, to io.Writer) error {
	for _, dir := range dirs {
		if _, err := fmt.Fprintln(to, Size(dir)); err != nil {
			return err
		}
	}
	return nil
}
