//go:build darwin && arm64

package site

import (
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

// A Way is how steps run on a Mac: in the system's sandbox, or each in a machine of its own. It has what the
// operations of the engine leave to it.
type Way interface {
	// Describe says what the Mac has, and as which images it offers itself.
	Describe() (*engine.Machine, error)
	// Resolve finds an image by its name, and returns the one with the numbers of all builds.
	Resolve(image string) (string, error)
	// Places finds the directories that containers have at fixed places, and refuses what cannot be a cache.
	Places(mounts []engine.Mount) (runner.Places, error)
	// Program is what starts the process of an attempt.
	Program() (string, error)
	// Env are the variables of a short command.
	Env() []string

	// Fill makes what an attempt starts from, in its new directory.
	Fill(dir string, a Begun) error
	// Base is the directory with what an attempt gets a copy of when it starts from an image. It is empty if
	// that is nothing.
	Base(image string) (string, error)
	// Run runs an attempt to its end. Begin waits until it calls begun, and says why if it fails before.
	Run(id string, stop <-chan os.Signal, log *Logbook, begun func() error) error
	// Settle does what Run does at its end, if the process was killed before.
	Settle(id string) error
	Measure(id string) (*engine.Use, error)
	Limit(id string, m engine.Memory) error
	// Keep makes an environment in a new directory of what an ended attempt has left.
	Keep(id, to string) error

	// Where is the place of a volume at the moment.
	Where(volume string) string
	// Others are items that are not at a usual place: volumes that an attempt has at the moment, or an image.
	Others() ([]engine.Item, error)
	// Drop deletes an image that is one of these.
	Drop(image string) error
	// Idle says whether nothing but the usual items keeps this installation here.
	Idle() (bool, error)
}

// A Site is what one installation of tugg has in a directory of its own on this Mac:
//
//	environments/<name>/image     the image under it; what else is there is up to the way
//	environments/<name>/size      what it takes beyond that from which it was made
//	environments/<name>/program   the runner, if it was made to bring that
//	volumes/<name>
//	attempts/<name>/attempt.json
//	attempts/<name>/lock          held by the process that sees to the attempt
//	attempts/<name>/started       is there from the moment at which it has begun
//	attempts/<name>/log
type Site struct {
	Way
	Dir          string
	Installation string
}

// The directories of a site.
const (
	Environments = "environments"
	Volumes      = macos.Volumes
	Attempts     = "attempts"

	Program = "program" // the runner in an environment that has only that
	own     = "size"    // in every other one

	trash      = ".trash-" // before a name: it is being deleted
	Unfinished = ".new-"   // before a name: it is being made

	endingPatience = 30 * time.Second // for the process of an attempt that is to end
	pollLog        = 50 * time.Millisecond
)

// Environment, Volume and Attempt are the paths of what has these names.
func (s *Site) Environment(id string) string { return filepath.Join(s.Dir, Environments, id) }

// Volume is a directory, or a file with a disk.
func (s *Site) Volume(id string) string { return filepath.Join(s.Dir, Volumes, id) }

// Attempt is a directory.
func (s *Site) Attempt(id string) string { return filepath.Join(s.Dir, Attempts, id) }

// Exists says whether there is something at a path.
func Exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// Serve does one operation. The process ends after it.
func (s *Site) Serve(operation string, in io.Reader, out io.Writer) error {
	if !engine.ValidID(s.Installation) {
		return Refuse(out, fmt.Errorf("%q cannot be the name of an installation", s.Installation))
	}
	syscall.Umask(0o022)
	r, err := request(in)
	if err != nil {
		return Refuse(out, err)
	}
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
			return Refuse(out, err) // for Begin, while it listens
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

func (s *Site) answer(operation string, r Request) (a Answer, err error) {
	switch operation {
	case Describe:
		a.Machine, err = s.Describe()
	case Resolve:
		var image string
		image, err = s.Resolve(r.Image)
		a.Image = &engine.Image{Name: image}
	case Begin:
		if r.Attempt == nil {
			return a, errors.New("there is no attempt in the request")
		}
		err = s.begin(*r.Attempt)
	case OutOfMemory:
		// The runner sees to that itself, and it is not under the limit.
		if !Exists(s.Attempt(r.ID)) {
			err = engine.ErrUnknown
		}
	case Measure:
		if !Exists(s.Attempt(r.ID)) {
			return a, engine.ErrUnknown
		}
		a.Use, err = s.Measure(r.ID)
	case Limit:
		if !Exists(s.Attempt(r.ID)) {
			return a, engine.ErrUnknown
		}
		err = s.Limit(r.ID, r.Memory)
	case Keep:
		err = s.keep(r.ID, r.Environment)
	case End:
		err = s.end(r.ID)
	case List:
		a.Items, err = s.list()
	case Weigh:
		a.Items, err = s.weigh()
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

// Make fills a new directory and gives it its name when it is complete. If there is one of this name
// by then, that one stays.
func Make(path string, fill func(dir string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), Unfinished)
	if err != nil {
		return err
	}
	if err := fill(dir); err != nil {
		return errors.Join(err, macos.Delete(dir))
	}
	if err := os.Rename(dir, path); err != nil {
		if Exists(path) {
			return macos.Delete(dir)
		}
		return errors.Join(err, macos.Delete(dir))
	}
	return nil
}

// bring makes an environment that has only a program.
func (s *Site) bring(r Request, in io.Reader, out io.Writer) error {
	to := s.Environment(r.Environment)
	there := Exists(to)
	if there && checksum(filepath.Join(to, Program)) != r.Sum { // a power cut can damage it
		if err := Erase(to); err != nil {
			return Write(out, failed(err))
		}
		there = false
	}
	if err := Write(out, Answer{There: there}); err != nil || there {
		return err
	}
	if err := Make(to, func(dir string) error {
		w, err := os.OpenFile(filepath.Join(dir, Program), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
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

// talk turns this process into a short command.
func (s *Site) talk(r Request, out io.Writer) error {
	path, args, err := s.talkOf(r)
	if err != nil {
		return Write(out, failed(err))
	}
	if err := Write(out, Answer{}); err != nil {
		return err
	}
	return syscall.Exec(path, args, s.Env())
}

func (s *Site) talkOf(r Request) (path string, args []string, err error) {
	if r.Talk == nil || len(r.Talk.Command) == 0 {
		return "", nil, errors.New("there is no command in the request")
	}
	path = filepath.Join(s.Environment(r.Talk.Environment), Program)
	if !Exists(path) {
		return "", nil, engine.ErrUnknown
	}
	places, err := s.Places(r.Talk.Mounts)
	if err != nil {
		return "", nil, err
	}
	confines, err := json.Marshal(runner.Confines{Places: places})
	return path, append(slices.Clone(r.Talk.Command), string(confines)), err
}

// follow sends the log from a place until the attempt has ended.
func (s *Site) follow(r Request, out io.Writer) error {
	dir := s.Attempt(r.ID)
	if !Exists(filepath.Join(dir, "started")) {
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
	b := make([]byte, 8*(runner.FrameHead+runner.FrameText))
	for at := r.From; ; {
		by, err := macos.Holder(filepath.Join(dir, "lock")) // before reading, so nothing comes after it
		if err != nil {
			return err
		}
		n, err := log.ReadAt(b, at)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		n = runner.WholeFrames(b[:n])
		if n > 0 {
			if _, err := out.Write(b[:n]); err != nil {
				return err
			}
			at += int64(n)
			continue
		}
		if by == 0 {
			_, err := out.Write(runner.Frame(runner.FrameEnd, nil))
			return err
		}
		time.Sleep(pollLog)
	}
}

// end ends an attempt by force.
func (s *Site) end(id string) error {
	dir := s.Attempt(id)
	if !Exists(dir) {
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
	return s.Settle(id)
}

func (s *Site) keep(id, environment string) error {
	dir := s.Attempt(id)
	if !Exists(filepath.Join(dir, "started")) {
		return engine.ErrUnknown
	}
	by, err := macos.Holder(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	if by != 0 {
		return engine.ErrRunning
	}
	if Exists(s.Environment(environment)) {
		return nil
	}
	if err := s.Settle(id); err != nil {
		return err
	}
	a, err := s.Read(id)
	if err != nil {
		return err
	}
	from := s.Environment(a.From.Environment)
	if a.From.Environment == "" || Exists(filepath.Join(from, Program)) { // which does not come along
		if from, err = s.Base(a.Image); err != nil {
			return err
		}
	}
	return Make(s.Environment(environment), func(to string) error {
		if err := s.Keep(id, to); err != nil {
			return err
		}
		image := filepath.Join(to, "image")
		if err := os.WriteFile(image, []byte(a.Image), 0o600); err != nil {
			return err
		}
		if err := macos.Flush(image); err != nil { // before that, macOS does not count everything
			return err
		}
		// macOS does not say how much of a copy is its own. That is what has come to it, as far as it was not
		// written over something else.
		size := runner.Size(to)
		if from != "" {
			size = max(0, size-runner.Size(from))
		}
		note := filepath.Join(to, own)
		if err := os.WriteFile(note, strconv.AppendInt(nil, size, 10), 0o600); err != nil {
			return err
		}
		return macos.Flush(note)
	})
}

func (s *Site) names(folder string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, folder))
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

func (s *Site) list() ([]engine.Item, error) {
	items := []engine.Item{}
	attempts, err := s.names(Attempts)
	if err != nil {
		return nil, err
	}
	for _, id := range attempts {
		by, err := macos.Holder(filepath.Join(s.Attempt(id), "lock"))
		if err != nil {
			return nil, err
		}
		items = append(items, engine.Item{Kind: engine.KindAttempt, ID: id, Running: by != 0})
	}
	volumes, err := s.names(Volumes)
	if err != nil {
		return nil, err
	}
	others, err := s.Others()
	if err != nil {
		return nil, err
	}
	for _, one := range others {
		if one.Kind == engine.KindVolume {
			volumes = append(volumes, one.ID)
		} else {
			items = append(items, one)
		}
	}
	slices.Sort(volumes)
	for _, id := range slices.Compact(volumes) {
		items = append(items, engine.Item{Kind: engine.KindVolume, ID: id})
	}
	environments, err := s.names(Environments)
	if err != nil {
		return nil, err
	}
	have, err := s.Describe()
	if err != nil {
		return nil, err
	}
	for _, id := range environments {
		image, err := s.ImageOf(id)
		if err != nil && !errors.Is(err, engine.ErrUnknown) { // it has just been removed
			return nil, err
		}
		// After an update of macOS or Xcode, what was made with the old one is of no use.
		useless := image != "" && !slices.Contains(have.Images, image)
		items = append(items, engine.Item{Kind: engine.KindEnvironment, ID: id, Useless: useless})
	}
	return items, nil
}

// weigh lists what can be made again, with its size.
func (s *Site) weigh() ([]engine.Item, error) {
	all, err := s.list()
	if err != nil {
		return nil, err
	}
	kept := []engine.Item{}
	for _, one := range all {
		switch one.Kind {
		case engine.KindVolume:
			one.Size = runner.Size(s.Where(one.ID))
		case engine.KindEnvironment:
			dir := s.Environment(one.ID)
			text, _ := os.ReadFile(filepath.Join(dir, own))
			if one.Size, err = strconv.ParseInt(string(text), 10, 64); err != nil {
				one.Size = runner.Size(dir)
			}
		default:
			continue
		}
		kept = append(kept, one)
	}
	return kept, nil
}

// ImageOf is the image under an environment. One that only brings a program has none.
func (s *Site) ImageOf(environment string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.Environment(environment), "image"))
	if errors.Is(err, fs.ErrNotExist) {
		if !Exists(s.Environment(environment)) {
			return "", engine.ErrUnknown
		}
		return "", nil
	}
	return string(b), err
}

func (s *Site) remove(item engine.Item) error {
	var path string
	switch item.Kind {
	case engine.KindAttempt:
		if err := s.end(item.ID); err != nil && !errors.Is(err, engine.ErrUnknown) {
			return err
		}
		path = s.Attempt(item.ID)
	case engine.KindVolume:
		path = s.Volume(item.ID)
	case engine.KindEnvironment:
		path = s.Environment(item.ID)
	case engine.KindImage:
		if err := s.Drop(item.ID); err != nil {
			return err
		}
		return s.Leave()
	case engine.KindTalk: // it ends with its connection
		return nil
	default:
		return fmt.Errorf("unknown kind: %q", item.Kind)
	}
	if err := Erase(path); err != nil {
		return err
	}
	return s.Leave()
}

// Erase deletes something with a name. Nobody finds half of it there.
func Erase(path string) error {
	gone := filepath.Join(filepath.Dir(path), trash+filepath.Base(path))
	for _, one := range []func() error{
		func() error { return macos.Delete(gone) }, // of a removal that broke off
		func() error { return IgnoreMissing(os.Rename(path, gone)) },
		func() error { return macos.Delete(gone) },
	} {
		if err := one(); err != nil {
			return err
		}
	}
	return nil
}

// IgnoreMissing leaves out the error that something is not there.
func IgnoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Leave deletes what is left of the installation when it has nothing here any more: this program.
func (s *Site) Leave() error {
	for _, folder := range []string{Attempts, Volumes, Environments} {
		if names, err := s.names(folder); err != nil || len(names) > 0 {
			return err
		}
	}
	if idle, err := s.Idle(); err != nil || !idle {
		return err
	}
	return macos.Delete(s.Dir)
}

// ReadJSON reads a file that Replace or a new attempt has written.
func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// CachePlace is where a cache is on macOS, for the directories that a step has there. It is in the project, or in
// the home directory where nothing of tugg's is.
func CachePlace(path, work, home string) (string, error) {
	top := work
	at, ok := strings.CutPrefix(path, runner.Inside.Work+"/")
	if !ok {
		at, ok = strings.CutPrefix(path, "~/")
		top = home
	}
	if !ok || !filepath.IsLocal(at) || filepath.Clean(at) != at || at == "." {
		return "", fmt.Errorf("on a Mac, a cache is in the project or in the home directory: %s", path)
	}
	if first, _, _ := strings.Cut(at, "/"); top == home && (first == ".tugg" || first == ".ssh") {
		return "", fmt.Errorf("%s belongs to tugg", path)
	}
	if at = filepath.Join(top, at); at == work {
		return "", fmt.Errorf("%s is there already", path)
	}
	return at, nil
}
