//go:build darwin && arm64

package mac

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/macos"
	"github.com/gotry-io/tugg/internal/runner"
)

// A site is what one installation of tugg has under the account:
//
//	environments/<name>/home      what installing left in the home directory
//	environments/<name>/image     the image under it
//	environments/<name>/program   the runner, if it was made to bring that
//	volumes/<name>
//	attempts/<name>/attempt.json
//	attempts/<name>/home          its copy of the environment, until it begins
//	attempts/<name>/lock          held by the process that sees to the attempt
//	attempts/<name>/started       is there from the moment at which it has begun
//	attempts/<name>/memory        how many bytes its processes can use, which the runner reads again and again
//	attempts/<name>/log
//	attempts/<name>/left          the home directory as the step left it
//
// The account and its home directory belong to one attempt at a time, whichever installation it is
// of: the one in the file "current", for which its process holds "account.lock".
type site struct {
	own  *macos.Account
	name string
}

const (
	folderEnvironments = "environments"
	folderVolumes      = macos.Volumes
	folderAttempts     = "attempts"
	left               = "left"    // in an attempt
	trash              = ".trash-" // before a name: it is being deleted
	unfinished         = ".new-"   // before a name: it is being made

	endingPatience = 30 * time.Second // for the process of an attempt that is to end
	pollLog        = 50 * time.Millisecond
)

func (s *site) dir() string { return filepath.Join(s.own.Place(), s.name) }

func (s *site) environment(id string) string {
	return filepath.Join(s.dir(), folderEnvironments, id)
}
func (s *site) volume(id string) string  { return filepath.Join(s.dir(), folderVolumes, id) }
func (s *site) attempt(id string) string { return filepath.Join(s.dir(), folderAttempts, id) }

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// Serve does one operation. The process ends after it.
func Serve(installation, operation string, in io.Reader, out io.Writer) error {
	// Whatever else happens, nothing is done under the account of a person.
	own, err := macos.Own()
	if err != nil {
		return Write(out, failed(err))
	}
	if !engine.ValidID(installation) {
		return Write(out, failed(fmt.Errorf("%q cannot be the name of an installation", installation)))
	}
	syscall.Umask(0o022)
	r, err := request(in)
	if err != nil {
		return Write(out, failed(err))
	}
	s := &site{own, installation}
	switch operation {
	case Import:
		return s.bring(r, in, out)
	case Talk:
		return s.talk(r, out)
	case Follow:
		go func() { // the other side has gone, and nobody reads the rest
			_, _ = io.Copy(io.Discard, in)
			os.Exit(0)
		}()
		return s.follow(r, out)
	case supervise:
		if err := s.supervise(r.ID); err != nil {
			return Write(out, failed(err)) // for Begin, while it listens
		}
		return nil
	}
	a, err := s.answer(operation, r)
	if err != nil {
		a = failed(err)
	}
	return Write(out, a)
}

// request reads a line, and nothing of what comes after it.
func request(in io.Reader) (Request, error) {
	var line []byte
	for b := make([]byte, 1); ; line = append(line, b[0]) {
		if _, err := io.ReadFull(in, b); err != nil {
			return Request{}, fmt.Errorf("reading the request: %w", err)
		}
		if b[0] == '\n' {
			break
		}
	}
	var r Request
	if err := json.Unmarshal(line, &r); err != nil {
		return r, fmt.Errorf("reading the request: %w", err)
	}
	ids := []string{r.ID, r.Environment}
	var mounts []engine.Mount
	if r.Item != nil {
		ids = append(ids, r.Item.ID)
	}
	if r.Talk != nil {
		ids, mounts = append(ids, r.Talk.Environment), r.Talk.Mounts
	}
	if r.Attempt != nil {
		ids, mounts = append(ids, r.Attempt.ID, r.Attempt.From.Environment), r.Attempt.Mounts
	}
	for _, m := range mounts {
		if m.Volume == "" {
			return r, errors.New("a volume has no name")
		}
		ids = append(ids, m.Volume)
	}
	for _, id := range ids { // they become names of directories
		if id != "" && !engine.ValidID(id) {
			return r, fmt.Errorf("%q cannot be a name", id)
		}
	}
	return r, nil
}

func (s *site) answer(operation string, r Request) (a Answer, err error) {
	switch operation {
	case Describe:
		a.Machine, err = describe(s.own)
	case Resolve:
		var found tools
		found, err = resolve(r.Image)
		a.Image = &engine.Image{Name: found.image}
	case Begin:
		if r.Attempt == nil {
			return a, errors.New("there is no attempt in the request")
		}
		err = s.begin(*r.Attempt)
	case OutOfMemory:
		// The runner sees to that itself, and it is not under the limit.
		if !exists(s.attempt(r.ID)) {
			err = engine.ErrUnknown
		}
	case Measure:
		a.Use, err = s.measure(r.ID)
	case Limit:
		err = s.limit(r.ID, r.Memory)
	case Keep:
		err = s.keep(r.ID, r.Environment)
	case End:
		err = s.end(r.ID)
	case List:
		a.Items, err = s.list()
	case Remove:
		if r.Item == nil {
			return a, errors.New("there is no item in the request")
		}
		err = s.remove(*r.Item)
	default:
		err = fmt.Errorf("unknown operation: %q", operation)
	}
	return a, err
}

// make fills a new directory and gives it its name when it is complete. If there is one of this name
// by then, that one stays.
func (s *site) make(path string, fill func(dir string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), unfinished)
	if err != nil {
		return err
	}
	if err := fill(dir); err != nil {
		return errors.Join(err, macos.Delete(dir))
	}
	if err := os.Rename(dir, path); err != nil {
		if exists(path) {
			return macos.Delete(dir)
		}
		return errors.Join(err, macos.Delete(dir))
	}
	return nil
}

// bring makes an environment that has only a program.
func (s *site) bring(r Request, in io.Reader, out io.Writer) error {
	to := s.environment(r.Environment)
	there := exists(to)
	if there && checksum(filepath.Join(to, "program")) != r.Sum { // a power cut can damage it
		if err := erase(to); err != nil {
			return Write(out, failed(err))
		}
		there = false
	}
	if err := Write(out, Answer{There: there}); err != nil || there {
		return err
	}
	if err := s.make(to, func(dir string) error {
		if err := os.Mkdir(filepath.Join(dir, "home"), 0o755); err != nil {
			return err
		}
		w, err := os.OpenFile(filepath.Join(dir, "program"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.CopyN(w, in, r.Size); err != nil { // what is not complete gets no name
			return errors.Join(err, w.Close())
		}
		return w.Close()
	}); err != nil {
		return Write(out, failed(err))
	}
	return Write(out, Answer{})
}

func checksum(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// places finds the directories that containers have at fixed places. The others are caches.
func (s *site) places(mounts []engine.Mount) (p runner.Places, caches []mount, err error) {
	p.Work = s.own.Work()
	for _, m := range mounts {
		volume := s.volume(m.Volume)
		switch m.Path {
		case runner.Inside.Store:
			p.Store = volume
		case runner.Inside.Attempt:
			p.Attempt = volume
		default:
			at, ok := strings.CutPrefix(m.Path, runner.Inside.Work+"/")
			top := p.Work
			if !ok {
				at, ok = strings.CutPrefix(m.Path, "~/")
				top = s.own.Home
			}
			if !ok || !filepath.IsLocal(at) || filepath.Clean(at) != at || at == "." {
				return p, nil, fmt.Errorf("on a Mac, a cache is in the project or in the home directory: %s", m.Path)
			}
			for _, one := range []string{".tugg", ".ssh"} {
				if first, _, _ := strings.Cut(at, "/"); top == s.own.Home && first == one {
					return p, nil, fmt.Errorf("%s belongs to tugg", m.Path)
				}
			}
			at = filepath.Join(top, at)
			if at == p.Work || slices.ContainsFunc(caches, func(c mount) bool { return c.At == at }) {
				return p, nil, fmt.Errorf("%s is there already", m.Path)
			}
			caches = append(caches, mount{Volume: volume, At: at})
			continue
		}
		if err := os.MkdirAll(volume, 0o700); err != nil {
			return p, nil, err
		}
	}
	slices.SortFunc(caches, func(a, b mount) int { return cmp.Compare(a.At, b.At) }) // the outer ones first
	return p, caches, nil
}

// talk turns this process into a short command.
func (s *site) talk(r Request, out io.Writer) error {
	path, args, err := s.talkOf(r)
	if err != nil {
		return Write(out, failed(err))
	}
	if err := Write(out, Answer{}); err != nil {
		return err
	}
	return syscall.Exec(path, args, []string{"HOME=" + s.own.Home, "TMPDIR=" + s.own.Temporary[0]})
}

func (s *site) talkOf(r Request) (path string, args []string, err error) {
	if r.Talk == nil || len(r.Talk.Command) == 0 {
		return "", nil, errors.New("there is no command in the request")
	}
	path = filepath.Join(s.environment(r.Talk.Environment), "program")
	if !exists(path) {
		return "", nil, engine.ErrUnknown
	}
	places, _, err := s.places(r.Talk.Mounts)
	if err != nil {
		return "", nil, err
	}
	confines, err := json.Marshal(runner.Confines{Places: places})
	return path, append(slices.Clone(r.Talk.Command), string(confines)), err
}

// follow sends the log from a place until the attempt has ended.
func (s *site) follow(r Request, out io.Writer) error {
	dir := s.attempt(r.ID)
	if !exists(filepath.Join(dir, "started")) {
		return Write(out, failed(engine.ErrUnknown))
	}
	log, err := os.Open(filepath.Join(dir, "log"))
	if err != nil {
		return Write(out, failed(err))
	}
	defer log.Close()
	if err := Write(out, Answer{}); err != nil {
		return err
	}
	b := make([]byte, 8*(frameHead+frameText))
	for at := r.From; ; {
		by, err := macos.Holder(filepath.Join(dir, "lock")) // before reading, so nothing comes after it
		if err != nil {
			return err
		}
		n, err := log.ReadAt(b, at)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		n = whole(b[:n])
		if n > 0 {
			if _, err := out.Write(b[:n]); err != nil {
				return err
			}
			at += int64(n)
			continue
		}
		if by == 0 {
			_, err := out.Write(frame(frameEnd, nil))
			return err
		}
		time.Sleep(pollLog)
	}
}

// end ends an attempt by force.
func (s *site) end(id string) error {
	dir := s.attempt(id)
	if !exists(dir) {
		return engine.ErrUnknown
	}
	signal := syscall.SIGTERM
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		by, err := macos.Holder(filepath.Join(dir, "lock"))
		if err != nil {
			return err
		}
		if by == 0 {
			break
		}
		if time.Since(began) > endingPatience {
			signal = syscall.SIGKILL
		}
		if time.Since(began) > 2*endingPatience {
			return fmt.Errorf("the process %d does not end", by)
		}
		if err := syscall.Kill(by, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("ending the process %d: %w", by, err)
		}
	}
	return s.settle(id)
}

// settle does what the process of an attempt does at its end, if it had no time for that.
func (s *site) settle(id string) error {
	for {
		now, err := s.current()
		if err != nil || now == nil || now.Installation != s.name || now.Attempt != id {
			return err
		}
		l, ok, err := macos.TakeNow(s.accountLock())
		if err != nil {
			return err
		}
		if ok {
			defer l.Unlock()
			return s.recover()
		}
		time.Sleep(10 * time.Millisecond) // another attempt does it just now, before it begins
	}
}

func (s *site) measure(id string) (*engine.Use, error) {
	if !exists(s.attempt(id)) {
		return nil, engine.ErrUnknown
	}
	now, err := s.current()
	if err != nil || now == nil || now.Installation != s.name || now.Attempt != id {
		return &engine.Use{}, err // it waits for the account, or has ended
	}
	use, err := s.own.Using(now.Group)
	if err != nil {
		return nil, err
	}
	return &engine.Use{Memory: use.Memory, Processor: use.Processor}, nil
}

func (s *site) memoryFile(id string) string { return filepath.Join(s.attempt(id), "memory") }

// sum is what the runner compares with. macOS decides by itself what it compresses, and counts that
// like the rest.
func sum(m engine.Memory) []byte { return strconv.AppendInt(nil, m.Limit+m.Swap, 10) }

func (s *site) limit(id string, m engine.Memory) error {
	if !exists(s.attempt(id)) {
		return engine.ErrUnknown
	}
	return replace(s.memoryFile(id), sum(m))
}

func (s *site) keep(id, environment string) error {
	dir := s.attempt(id)
	if !exists(filepath.Join(dir, "started")) {
		return engine.ErrUnknown
	}
	by, err := macos.Holder(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	if by != 0 {
		return engine.ErrRunning
	}
	if exists(s.environment(environment)) {
		return nil
	}
	if err := s.settle(id); err != nil {
		return err
	}
	if !exists(filepath.Join(dir, left)) {
		return errors.New("what the attempt has left could not be kept; its log says why")
	}
	var a begun
	if err := readJSON(filepath.Join(dir, "attempt.json"), &a); err != nil {
		return err
	}
	return s.make(s.environment(environment), func(to string) error {
		if err := macos.Clone(filepath.Join(dir, left), filepath.Join(to, "home")); err != nil {
			return err
		}
		image := filepath.Join(to, "image")
		if err := os.WriteFile(image, []byte(a.Image), 0o600); err != nil {
			return err
		}
		return macos.Flush(image)
	})
}

func (s *site) names(folder string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir(), folder))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var names []string
	for _, e := range entries {
		if engine.ValidID(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names, err
}

func (s *site) list() ([]engine.Item, error) {
	items := []engine.Item{}
	attempts, err := s.names(folderAttempts)
	if err != nil {
		return nil, err
	}
	for _, id := range attempts {
		by, err := macos.Holder(filepath.Join(s.attempt(id), "lock"))
		if err != nil {
			return nil, err
		}
		items = append(items, engine.Item{Kind: engine.KindAttempt, ID: id, Running: by != 0})
	}
	volumes, err := s.names(folderVolumes)
	if err != nil {
		return nil, err
	}
	now, err := s.current()
	if err != nil {
		return nil, err
	}
	if now != nil && now.Installation == s.name { // caches are at their places while an attempt goes on
		for _, m := range now.Mounts {
			volumes = append(volumes, filepath.Base(m.Volume))
		}
	}
	slices.Sort(volumes)
	for _, id := range slices.Compact(volumes) {
		items = append(items, engine.Item{Kind: engine.KindVolume, ID: id})
	}
	environments, err := s.names(folderEnvironments)
	if err != nil {
		return nil, err
	}
	have, err := have()
	if err != nil {
		return nil, err
	}
	for _, id := range environments {
		image, err := s.imageOf(id)
		if err != nil && !errors.Is(err, engine.ErrUnknown) { // it has just been removed
			return nil, err
		}
		// After an update of macOS or Xcode, what was made with the old one is of no use.
		useless := image != "" && !slices.ContainsFunc(have, func(t tools) bool { return t.image == image })
		items = append(items, engine.Item{Kind: engine.KindEnvironment, ID: id, Useless: useless})
	}
	return items, nil
}

// imageOf is the image under an environment. One that only brings a program has none.
func (s *site) imageOf(environment string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.environment(environment), "image"))
	if errors.Is(err, fs.ErrNotExist) {
		if !exists(s.environment(environment)) {
			return "", engine.ErrUnknown
		}
		return "", nil
	}
	return string(b), err
}

func (s *site) remove(item engine.Item) error {
	var path string
	switch item.Kind {
	case engine.KindAttempt:
		if err := s.end(item.ID); err != nil && !errors.Is(err, engine.ErrUnknown) {
			return err
		}
		path = s.attempt(item.ID)
	case engine.KindVolume:
		path = s.volume(item.ID)
	case engine.KindEnvironment:
		path = s.environment(item.ID)
	case engine.KindTalk, engine.KindImage: // a talk ends with its connection, and tugg brings no image
		return nil
	default:
		return fmt.Errorf("unknown kind: %q", item.Kind)
	}
	if err := erase(path); err != nil {
		return err
	}
	return s.leave()
}

// erase deletes something with a name. Nobody finds half of it there.
func erase(path string) error {
	gone := filepath.Join(filepath.Dir(path), trash+filepath.Base(path))
	for _, one := range []func() error{
		func() error { return macos.Delete(gone) }, // of a removal that broke off
		func() error { return ignoreMissing(os.Rename(path, gone)) },
		func() error { return macos.Delete(gone) },
	} {
		if err := one(); err != nil {
			return err
		}
	}
	return nil
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// leave deletes what is left of the installation when it has nothing here any more: this program.
func (s *site) leave() error {
	for _, folder := range []string{folderAttempts, folderVolumes, folderEnvironments} {
		if names, err := s.names(folder); err != nil || len(names) > 0 {
			return err
		}
	}
	if now, err := s.current(); err != nil || now != nil && now.Installation == s.name {
		return err
	}
	return macos.Delete(s.dir())
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
