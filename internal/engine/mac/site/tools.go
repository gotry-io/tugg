//go:build darwin && arm64

package site

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/engine"
)

// On a Mac, the system and Apple's tools take the place of an image. Their names have the numbers
// of their builds, so an update of one of them gives another image:
//
//	macos:27.3.1-26C91,tools:27.2.0.0.1        with the Command Line Tools
//	macos:27.3.1-26C91,xcode:27.2-27B52
const (
	// CommandLineTools is where Apple installs them.
	CommandLineTools = "/Library/Developer/CommandLineTools"
	noTools          = "this Mac has neither Apple's Command Line Tools nor an Xcode in /Applications. Without them there is no compiler and no Git; they are installed with: xcode-select --install"
)

// Tools are the compilers of this Mac, with the system.
type Tools struct {
	Version   string // of an Xcode
	Name      string // with the number of the build
	Image     string // with the system
	Directory string // for DEVELOPER_DIR
}

func output(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(b)), err
}

// System is the macOS of this Mac as the first part of an image's name.
func System() (string, error) {
	version, err := output("/usr/bin/sw_vers", "-productVersion")
	if err != nil {
		return "", fmt.Errorf("asking for the version of macOS: %w", err)
	}
	build, err := output("/usr/bin/sw_vers", "-buildVersion")
	if err != nil {
		return "", fmt.Errorf("asking for the version of macOS: %w", err)
	}
	return "macos:" + version + "-" + build, nil
}

// Have lists the compilers of this Mac, together with a system: the Command Line Tools, and then each Xcode, the
// newest first. The first one is for steps that name no Xcode.
func Have(system string) ([]Tools, error) {
	var found []Tools
	// What is known of a package stays when somebody deletes the directory.
	if about, err := output("/usr/sbin/pkgutil", "--pkg-info=com.apple.pkg.CLTools_Executables"); err == nil && Exists(CommandLineTools+"/usr/bin/git") {
		for line := range strings.Lines(about) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "version: "); ok {
				found = append(found, Tools{Name: "tools:" + v, Directory: CommandLineTools})
			}
		}
	}
	apps, err := filepath.Glob("/Applications/Xcode*.app/Contents/version.plist")
	if err != nil {
		return nil, err
	}
	for _, about := range apps {
		version, err := output("/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", about)
		if err != nil {
			continue // another program whose name begins like this
		}
		build, err := output("/usr/bin/plutil", "-extract", "ProductBuildVersion", "raw", about)
		if err != nil {
			continue
		}
		found = append(found, Tools{Version: version, Name: "xcode:" + version + "-" + build, Directory: filepath.Join(filepath.Dir(about), "Developer")})
	}
	slices.SortStableFunc(found, func(a, b Tools) int {
		if a.Version == "" || b.Version == "" {
			return cmp.Compare(a.Version, b.Version)
		}
		return Newer(b.Version, a.Version)
	})
	if len(found) == 0 {
		return nil, errors.New(noTools)
	}
	for i := range found {
		found[i].Image = system + "," + found[i].Name
	}
	return found, nil
}

// Newer compares two versions by their numbers, like cmp.Compare.
func Newer(a, b string) int {
	numbers := func(version string) (all []int) {
		for one := range strings.SplitSeq(version, ".") {
			n, _ := strconv.Atoi(one)
			all = append(all, n)
		}
		return all
	}
	return slices.Compare(numbers(a), numbers(b))
}

// Find finds an image by its name: "macos", "xcode" for the newest one, "xcode:" and a version, or one with builds.
// All are those that this Mac offers.
func Find(all []Tools, name string) (Tools, error) {
	var versions []string
	for _, one := range all {
		if engine.Offers([]string{one.Image}, name) {
			return one, nil
		}
		if one.Version != "" {
			versions = append(versions, one.Version)
		}
	}
	version, isXcode := strings.CutPrefix(name, "xcode:")
	why := "this Mac does not have " + name
	switch {
	case name == engine.AnyXcode:
		why = "this Mac has no Xcode in /Applications"
	case isXcode && len(versions) == 0:
		why = fmt.Sprintf("this Mac does not have Xcode %s, and no other one in /Applications", version)
	case isXcode:
		why = fmt.Sprintf("this Mac does not have Xcode %s, but %s", version, strings.Join(versions, ", "))
	}
	return Tools{}, Refusal{engine.ErrNoImage, why}
}

// Computer describes this Mac without its images. what tells ways and accounts on it apart.
func Computer(what string) (*engine.Machine, error) {
	// The identifier of a computer is nobody else's business, so only a checksum leaves it.
	var id [16]byte
	var wait syscall.Timespec
	//lint:ignore SA1019 the function in the system's library needs cgo
	if _, _, errno := unix.Syscall(unix.SYS_GETHOSTUUID, uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&wait)), 0); errno != 0 {
		return nil, fmt.Errorf("asking which Mac this is: %w", errno)
	}
	sum := sha256.Sum256(append(id[:], what...))
	memory, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return nil, fmt.Errorf("asking for the memory: %w", err)
	}
	return &engine.Machine{ID: "mac-" + hex.EncodeToString(sum[:16]), Architecture: runtime.GOARCH, Processors: runtime.NumCPU(), Memory: int64(memory)}, nil
}
