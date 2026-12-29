//go:build darwin && arm64

package machine

import (
	"fmt"
	"strings"

	"github.com/gotry-io/tugg/internal/virtual/network"
)

// setup are the functions for the script that makes a machine ready for its step.
//
// The kernel numbers disks in any order. The one of a cache is known by the name of its partition, and the file
// system on it, in a container of its own, appears a moment later than that. /etc/fstab keeps macOS from mounting it somewhere by itself. The
// first time, a cache begins with what the environment has at its place.
//
// macOS writes down what changes on each disk, in a directory at the top that only root can change, so "chmod -R"
// would fail there. "no_log" keeps it from that, and the directory belongs to the account like the rest.
//
// An environment has the files of the attempt from which it was made, with its record. Nothing of them may be
// there when another one begins.
const setup = `set -e
umask 022
rm -rf %[1]s
mkdir %[1]s %[1]s/store %[1]s/attempt
install -d -o tugg -g staff /Users/tugg/work
disks() { ioreg -w0 -l -rn "$1" | sed -n 's/.*"BSD Name" = "\(.*\)"/\1/p'; }
await() {
	for i in $(seq 200); do
		if [ $(disks "$1" | wc -l) -ge "$2" ]; then return; fi
		sleep 0.05
	done
	return 1
}
attach() { await "$1" 3 && mount -t apfs "/dev/$(disks "$1" | tail -1)" "$2"; }
cache() {
	sudo -n -u tugg mkdir -p "$2" 2>/dev/null || mkdir -p "$2"
	if [ "$3" = old ]; then
		why=$(attach "$1" "$2" 2>&1) || echo "lost $1" $why
		return
	fi
	await "$1" 1
	newfs_apfs -v tugg "/dev/$(disks "$1" | head -1)" >&2
	if [ -n "$(ls -A "$2")" ]; then
		mkdir -p %[1]s/fresh
		attach "$1" %[1]s/fresh
		ditto "$2" %[1]s/fresh
		umount %[1]s/fresh
	fi
	attach "$1" "$2"
	mkdir -p "$2/.fseventsd"
	touch "$2/.fseventsd/no_log"
	chown tugg:staff "$2"
	chown -R tugg:staff "$2/.fseventsd"
	chmod -R -N "$2/.fseventsd"
}
compilers() {
	mkdir -p "$1"
	mount_virtiofs -o ro compilers "$1"
	xcode-select --switch "$2"
}
`

const compilersTag = "compilers" // of the shared directory

// setupFor writes the script for a step. It answers with the directory for temporary files, and with the caches
// that could not be read.
func setupFor(o offer, all []place, closed bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, setup, guest.top)
	fmt.Fprintf(&b, "compilers %s %s\n", quoted(shared(o.Directory)), quoted(o.Directory))
	for _, c := range all {
		state := "old"
		if c.fresh {
			state = "new"
		}
		fmt.Fprintf(&b, "cache %s %s %s\n", diskName(c.volume), quoted(c.at), state)
	}
	if closed { // so that whatever wants to go there fails at once
		fmt.Fprintf(&b, "route -qn delete default %s >/dev/null || true\n", network.Gateway)
	}
	b.WriteString("echo \"temporary $(sudo -n -u tugg getconf DARWIN_USER_TEMP_DIR)\"\n")
	return b.String()
}

// A place is a cache with its disk.
type place struct {
	cache
	fresh bool // there is no file system on it yet
}

func diskName(volume string) string { return "tugg-" + short(volume) }

// shared is the directory that a machine gets of the Mac for these compilers: a whole Xcode, or the Command Line
// Tools.
func shared(compilers string) string {
	app, _, _ := strings.Cut(compilers, "/Contents/")
	return app
}
