//go:build darwin && arm64

package mac

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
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
	"github.com/gotry-io/tugg/internal/macos"
)

// On a Mac, the system and Apple's tools take the place of an image. Their names have the numbers
// of their builds, so an update of one of them gives another image:
//
//	macos:27.3.1-26C91,tools:27.2.0.0.1        with the Command Line Tools
//	macos:27.3.1-26C91,xcode:27.2-27B52
const (
	commandLineTools = "/Library/Developer/CommandLineTools"
	noTools          = "this Mac has neither Apple's Command Line Tools nor an Xcode in /Applications. Without them there is no compiler and no Git; they are installed with: xcode-select --install"
)

type tools struct {
	version   string // of an Xcode
	image     string
	directory string // for DEVELOPER_DIR
}

func output(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(b)), err
}

// have lists what this Mac offers as images: the Command Line Tools, and then each Xcode, the newest
// first. The first one is for steps that name no Xcode.
func have() ([]tools, error) {
	version, err := output("/usr/bin/sw_vers", "-productVersion")
	if err != nil {
		return nil, fmt.Errorf("asking for the version of macOS: %w", err)
	}
	build, err := output("/usr/bin/sw_vers", "-buildVersion")
	if err != nil {
		return nil, fmt.Errorf("asking for the version of macOS: %w", err)
	}
	system := "macos:" + version + "-" + build
	var found []tools
	// What is known of a package stays when somebody deletes the directory.
	if about, err := output("/usr/sbin/pkgutil", "--pkg-info=com.apple.pkg.CLTools_Executables"); err == nil && exists(commandLineTools+"/usr/bin/git") {
		for line := range strings.Lines(about) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "version: "); ok {
				found = append(found, tools{image: system + ",tools:" + v, directory: commandLineTools})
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
		found = append(found, tools{version, system + ",xcode:" + version + "-" + build, filepath.Join(filepath.Dir(about), "Developer")})
	}
	slices.SortStableFunc(found, func(a, b tools) int {
		if a.version == "" || b.version == "" {
			return cmp.Compare(a.version, b.version)
		}
		return newer(b.version, a.version)
	})
	if len(found) == 0 {
		return nil, errors.New(noTools)
	}
	return found, nil
}

// newer compares two versions by their numbers.
func newer(a, b string) int {
	numbers := func(version string) (all []int) {
		for one := range strings.SplitSeq(version, ".") {
			n, _ := strconv.Atoi(one)
			all = append(all, n)
		}
		return all
	}
	return slices.Compare(numbers(a), numbers(b))
}

// resolve finds an image by its name: "macos", "xcode:" and a version, or one with builds.
func resolve(name string) (tools, error) {
	all, err := have()
	if err != nil {
		return tools{}, err
	}
	var versions []string
	for _, one := range all {
		if engine.Offers([]string{one.image}, name) {
			return one, nil
		}
		if one.version != "" {
			versions = append(versions, one.version)
		}
	}
	version, isXcode := strings.CutPrefix(name, "xcode:")
	why := "this Mac does not have " + name
	switch {
	case isXcode && len(versions) == 0:
		why = "this Mac has no Xcode in /Applications"
	case isXcode:
		why = fmt.Sprintf("this Mac does not have Xcode %s, but %s", version, strings.Join(versions, ", "))
	}
	return tools{}, refusal{engine.ErrNoImage, why}
}

func describe(own *macos.Account) (*engine.Machine, error) {
	// The identifier of a computer is nobody else's business, so only a checksum leaves it.
	var id [16]byte
	var wait syscall.Timespec
	//lint:ignore SA1019 the function in the system's library needs cgo
	if _, _, errno := unix.Syscall(unix.SYS_GETHOSTUUID, uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&wait)), 0); errno != 0 {
		return nil, fmt.Errorf("asking which Mac this is: %w", errno)
	}
	sum := sha256.Sum256(append(id[:], own.Name...))
	memory, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return nil, fmt.Errorf("asking for the memory: %w", err)
	}
	all, err := have()
	if err != nil {
		return nil, err
	}
	m := &engine.Machine{ID: "mac-" + hex.EncodeToString(sum[:16]), Architecture: runtime.GOARCH, Processors: runtime.NumCPU(), Memory: int64(memory)}
	for _, one := range all {
		m.Images = append(m.Images, one.image)
	}
	return m, nil
}

// surroundings are the variables that a command finds, and nothing of what an SSH session has.
func surroundings(own *macos.Account, image string) ([]string, error) {
	all := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "SHELL=/bin/sh", "HOME=" + own.Home, "USER=" + own.Name, "LOGNAME=" + own.Name,
		"TMPDIR=" + own.Temporary[0] + string(os.PathSeparator),
	}
	if image == "" {
		return all, nil
	}
	tools, err := resolve(image)
	return append(all, "DEVELOPER_DIR="+tools.directory), err
}
