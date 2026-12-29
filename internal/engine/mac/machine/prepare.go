//go:build darwin && arm64

package machine

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/virtual/network"
	"github.com/gotry-io/tugg/internal/vz"
)

// Preparing a Mac makes the systems from which machines start: one as Apple installs it, and a copy without what no
// command needs (docs/design/macos-machines.md). All of it happens in a directory of its own, so an old system can
// be used until the new one is complete.

const (
	leastSystem = 27        // the first macOS that makes the first account of a machine by itself
	diskSize    = 256 << 30 // of a machine. It takes only the space of what is written to it
	systemsNeed = 34 << 30  // on the disk of the Mac, beside the installer
	smallerNeed = 10 << 30  // if only the system that is made smaller is missing

	firstTime    = 10 * time.Minute // for the first start, which macOS uses to set itself up
	furnishTime  = 5 * time.Minute
	installTries = 3 // On a busy Mac, Apple's installer can lose the machine
	smallerTries = 2 // for the system that is made smaller
	gigabyte     = 1 << 30
)

func (m *machines) making() string { return filepath.Join(m.Dir, "making") }

// installerOf is a file whose name ends as Apple's framework wants it.
func installerOf(making string, next vz.Installer) string {
	return filepath.Join(making, "installer-"+next.Build+".ipsw")
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return site.Replace(path, b)
}

// look finds out what a preparation would do.
func (m *machines) look(ctx context.Context) (p site.Preparation, err error) {
	p, _, err = m.plan(ctx)
	return p, err
}

func (m *machines) plan(ctx context.Context) (p site.Preparation, next vz.Installer, err error) {
	system, err := site.System()
	if err != nil {
		return p, next, err
	}
	version := strings.TrimPrefix(system, "macos:")
	if major, _, _ := strings.Cut(version, "."); func() bool { n, err := strconv.Atoi(major); return err != nil || n < leastSystem }() {
		return p, next, fmt.Errorf("this Mac has macOS %s. Machines with macOS need %d or later", version, leastSystem)
	}
	if _, err := site.Have(system); err != nil {
		return p, next, err
	}
	if have, err := m.about(); err == nil {
		p.Has, p.Lacks = strings.TrimPrefix(have.System, "macos:"), have.Why
	} else if !errors.Is(err, os.ErrNotExist) {
		return p, next, err
	}
	if next, err = vz.Newest(); err != nil {
		return p, next, fmt.Errorf("asking Apple for the newest macOS: %w", err)
	}
	p.Newest = next.Version + "-" + next.Build
	var fs unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(filepath.Dir(m.Dir)), &fs); err != nil { // the home directory, which is there
		return p, next, err
	}
	p.Free = int64(fs.Bavail) * int64(fs.Bsize)
	if p.Has == p.Newest {
		if p.Lacks != "" {
			p.Needs = smallerNeed
		}
		return p, next, nil
	}
	size := int64(0)
	if to := installerOf(m.making(), next); !site.Exists(to) {
		if size, err = sizeOf(ctx, next.URL); err != nil {
			return p, next, fmt.Errorf("asking Apple for the installer: %w", err)
		}
		p.Fetch = size
		var part fetching // a preparation that broke off
		if site.ReadJSON(to+".part.json", &part) == nil && part.URL == next.URL {
			p.Fetch = max(0, size-int64(len(part.Done))*pieceSize)
		}
	}
	p.Needs = p.Fetch + systemsNeed
	return p, next, nil
}

// servePrepare makes the systems, and says how it goes on. It ends when nobody listens any more; the next one goes
// on with the installer that is there.
func (m *machines) servePrepare(in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		_, _ = io.Copy(io.Discard, in)
		cancel(errors.New("the connection has ended"))
	}()
	if err := site.Write(out, site.Answer{}); err != nil {
		return err
	}
	err := m.prepare(ctx, func(passing bool, format string, a ...any) {
		_ = site.Write(out, site.News{Text: fmt.Sprintf(format, a...), Passing: passing})
	})
	if err != nil {
		return site.Write(out, site.News{Problem: err.Error()})
	}
	return site.Write(out, site.News{Done: true})
}

// A sayer passes on what happens at the moment. The next words take the place of passing ones.
type sayer func(passing bool, format string, a ...any)

func (m *machines) prepare(ctx context.Context, say sayer) error {
	making := m.making()
	if err := os.MkdirAll(making, 0o700); err != nil {
		return err
	}
	lock, ok, err := macos.TakeNow(filepath.Join(making, "lock"))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("another command prepares this Mac at the moment")
	}
	defer lock.Unlock()
	p, next, err := m.plan(ctx)
	if err != nil {
		return err
	}
	if p.Free < p.Needs {
		return fmt.Errorf("there are %d GB free on this Mac, and it needs %d", p.Free/gigabyte, p.Needs/gigabyte)
	}
	// Without anybody at it, the Mac would go to sleep.
	if err := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())).Start(); err != nil {
		return err
	}
	system := filepath.Join(making, SystemImage)
	if err := macos.Delete(system); err != nil {
		return err
	}
	switch {
	case p.Has != p.Newest:
		err = m.install(ctx, system, next, say)
	case p.Lacks != "":
		err = macos.Clone(m.system(), system)
	default:
		return macos.Delete(making)
	}
	if err != nil {
		return err
	}

	about := About{System: "macos:" + p.Newest}
	small := filepath.Join(system, "small")
	for try := 1; try <= smallerTries; try++ {
		say(true, "Making it smaller.")
		if err = smaller(ctx, system, try, say); err == nil {
			break
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
	}
	if about.Small = err == nil; about.Small {
		say(false, "Made it smaller, so that it starts sooner and leaves more memory to your commands.")
	} else {
		about.Why = err.Error()
		say(false, "It could not be made smaller, so commands get it as Apple installs it: %v", err)
		if err := macos.Delete(small); err != nil {
			return err
		}
	}

	for _, one := range []string{"original/disk", "original/aux", "small/disk", "small/aux", "model", "id", "key", "password"} {
		if err := site.IgnoreMissing(toDisk(filepath.Join(system, one))); err != nil {
			return err
		}
	}
	if err := errors.Join(writeJSON(filepath.Join(system, "about"), about), site.Erase(m.system()), os.Rename(system, m.system())); err != nil {
		return err
	}
	return macos.Delete(making)
}

// install makes the system as Apple installs it.
func (m *machines) install(ctx context.Context, system string, next vz.Installer, say sayer) error {
	installer := installerOf(m.making(), next)
	if !site.Exists(installer) {
		size, err := sizeOf(ctx, next.URL)
		if err != nil {
			return err
		}
		began, first := time.Now(), int64(-1)
		if err := fetch(ctx, next.URL, installer, size, func(done int64) {
			if first < 0 {
				first = done
			}
			left := ""
			if past := time.Since(began); past > time.Minute && done > first {
				rest := time.Duration(float64(past) * float64(size-done) / float64(done-first))
				left = fmt.Sprintf(", about %d minutes left", int(rest.Minutes())+1)
			}
			say(true, "Fetching macOS %s from Apple: %.1f of %.1f GB%s", next.Version, float64(done)/gigabyte, float64(size)/gigabyte, left)
		}); err != nil {
			return fmt.Errorf("fetching macOS from Apple: %w", err)
		}
		say(false, "Fetched macOS %s from Apple: %.1f GB.", next.Version, float64(size)/gigabyte)
	}

	for try := 1; ; try++ {
		err := original(ctx, system, installer, next.Build, say)
		if err == nil {
			say(false, "Installed it.")
			return nil
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if try == installTries {
			return err
		}
		say(false, "It could not be installed, so tugg tries it again: %v", err)
	}
}

// original makes the system as Apple installs it, from the beginning.
func original(ctx context.Context, system, installer, build string, say sayer) error {
	to := filepath.Join(system, "original")
	if err := errors.Join(macos.Delete(system), os.MkdirAll(to, 0o700)); err != nil {
		return err
	}
	say(true, "Installing it.")
	if err := vz.Install(ctx, installer, vz.In(to, system), diskSize, func(part float64) {
		say(true, "Installing it: %.0f%%", 100*part)
	}); err != nil {
		return fmt.Errorf("installing macOS: %w", err)
	}
	say(true, "Starting it for the first time.")
	// Of an administrator who needs it only to turn off the protection.
	if err := os.WriteFile(filepath.Join(system, "password"), []byte(rand.Text()), 0o600); err != nil {
		return err
	}
	if err := furnish(ctx, system, to, build); err != nil {
		return fmt.Errorf("the first start of macOS: %w", err)
	}
	return nil
}

// furnish starts a system that was just installed, and makes in it what tugg needs to use it.
func furnish(ctx context.Context, system, original, build string) error {
	password, err := passwordOf(system)
	if err != nil {
		return err
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	block, err := ssh.MarshalPrivateKey(private, "tugg")
	if err != nil {
		return err
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(system, "key"), pem.EncodeToMemory(block), 0o600); err != nil {
		return err
	}
	g, err := start(ctx, making(system, original), false, func(vm *vz.Machine) error { return vm.StartFirst(guest.user, password) })
	if err != nil {
		return err
	}
	defer g.cut()
	if err := g.connect(firstTime, ssh.Password(password), ssh.KeyboardInteractive(func(_, _ string, asked []string, _ []bool) ([]string, error) {
		answers := make([]string, len(asked))
		for i := range answers {
			answers[i] = password
		}
		return answers, nil
	})); err != nil {
		return err
	}
	const rule = `echo "tugg ALL=(ALL) NOPASSWD: ALL" > /etc/sudoers.d/tugg && chmod 440 /etc/sudoers.d/tugg && echo there`
	if err := g.talk(setupTime, "sudo -S -p '' sh -c "+quoted(rule), func(conn io.ReadWriter) error {
		if _, err := io.WriteString(conn, password+"\n"); err != nil {
			return err
		}
		if b, err := io.ReadAll(conn); err != nil || !strings.Contains(string(b), "there") {
			return errors.Join(err, errors.New("the account does not become an administrator"))
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := g.root(furnishTime, fmt.Sprintf(furnishing, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))),
		network.Machine, network.Mask, network.Gateway, macos.Marker, build)); err != nil {
		return err
	}
	if !g.shut() {
		return errors.New("it did not shut down")
	}
	return nil
}

func passwordOf(system string) (string, error) {
	b, err := os.ReadFile(filepath.Join(system, "password"))
	return string(b), err
}

// making is a machine in which a system is prepared.
func making(system, dir string) vz.Config {
	return vz.Config{Files: vz.In(dir, system), Processors: 4, Memory: engine.LeastMacOSMemory, Throwaway: true}
}

// furnishing lets the key in, and gives the machine its fixed address, because asking for one takes ten seconds. The
// line in /etc/fstab is for the disks of caches, which the setup of a step mounts. Updates, the search index and
// sleep would only disturb a machine that lives for one step.
const furnishing = `set -e
[ "$(sw_vers -buildVersion)" = %[6]s ] || { echo "it is another version of macOS" >&2; exit 1; }
install -d -o tugg -g staff -m 700 /Users/tugg/.ssh
echo '%[1]s' > /Users/tugg/.ssh/authorized_keys
chown tugg:staff /Users/tugg/.ssh/authorized_keys
chmod 600 /Users/tugg/.ssh/authorized_keys
echo 'LABEL=tugg none apfs rw,noauto' >> /etc/fstab
ln -sf /var/db/timezone/zoneinfo/UTC /etc/localtime
softwareupdate --schedule off >&2
mdutil -a -i off >&2
pmset -a sleep 0 displaysleep 0 disksleep 0 >&2
touch %[5]s
service=$(networksetup -listallnetworkservices | sed -n 2p)
networksetup -setdnsservers "$service" %[4]s
networksetup -setv6off "$service"
networksetup -setmanual "$service" %[2]s %[3]s %[4]s
rm -f /var/db/dhcpclient/leases/*
sync
`

//go:embed keep.txt
var keep string // the services that stay, one in each line

// smaller makes a copy of a system without what no command needs. A second try takes more time for each screen.
func smaller(ctx context.Context, system string, try int, say sayer) error {
	small := filepath.Join(system, "small")
	password, err := passwordOf(system)
	if err := errors.Join(err, macos.Delete(small), os.MkdirAll(small, 0o700), copyDisks(filepath.Join(system, "original"), small)); err != nil {
		return err
	}
	if err := turnOff(ctx, making(system, small), password, try, say); err != nil {
		return fmt.Errorf("turning off its protection: %w", err)
	}
	in := func(script string) (string, error) {
		g, err := start(ctx, making(system, small), false, (*vz.Machine).Start)
		if err != nil {
			return "", err
		}
		defer g.cut()
		if err := g.enter(firstTime, system); err != nil {
			return "", err
		}
		said, err := g.root(furnishTime, script)
		if err == nil && !g.shut() {
			err = errors.New("it did not shut down")
		}
		return said, err
	}
	say(true, "Turning off what no command needs.")
	if _, err := in(fmt.Sprintf(slimming, keep)); err != nil {
		return err
	}
	// The next start does without them, and puts in order what depends on that.
	_, err = in("sleep 5; sync")
	return err
}

const slimming = `set -e
csrutil status | grep -q disabled || { echo 'its protection is still on' >&2; exit 1; }
cat > /tmp/keep <<'KEEP'
%sKEEP
launchctl print system | sed -n '/^	services = {/,/^	}/p' | awk 'NF >= 3 { print $NF }' | grep '^com\.apple\.' | sort -u | grep -vxF -f /tmp/keep > /tmp/off
[ "$(wc -l < /tmp/off)" -gt 100 ]
while read -r one; do launchctl disable "system/$one"; done < /tmp/off
rm -f /tmp/keep /tmp/off
rm -f /System/Volumes/Preboot/*/cryptex1/current/rosetta.dmg* /System/Volumes/Preboot/*/cryptex1/current/os.clone.dmg
sync
`
