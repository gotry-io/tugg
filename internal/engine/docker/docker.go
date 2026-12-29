// Package docker runs steps with Docker. Nothing outside knows that it does.
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/gotry-io/tugg/internal/engine"
)

// Everything tugg places has these labels.
const (
	labelOwner = "tugg" // the installation
	labelKind  = "tugg.kind"
	labelID    = "tugg.id"
)

const (
	// talkMemory is enough for the runner to send and receive files.
	talkMemory = 512 << 20
	// share is a step's claim on processors that others want too. Docker's default is 1024.
	share = 256
)

// The runner bounds what a step writes. This bounds the file the engine keeps of it, well above.
var logging = container.LogConfig{Type: "local", Config: map[string]string{"max-size": "256m", "max-file": "2"}}

// Engine is Docker on one worker.
type Engine struct {
	api    *client.Client
	owner  string
	logins Logins
	whole  bool // the machine has nothing but what is tugg's

	mu     sync.Mutex
	masked []string // see masks
}

var _ engine.Engine = (*Engine)(nil)

// A Dial connects to a Docker.
type Dial func(context.Context) (net.Conn, error)

// Socket connects to the Docker that listens on a Unix socket of this machine.
func Socket(path string) Dial {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

// Logins finds the login for an image, whose name begins with its registry. It is empty if there is
// none.
type Logins func(ctx context.Context, image string) (engine.Login, error)

// New uses the Docker that a function connects to. The installation keeps apart what several
// installations of tugg place on one worker.
func New(installation string, dial Dial, logins Logins) (*Engine, error) {
	if !engine.ValidID(installation) {
		return nil, fmt.Errorf("not the name of an installation: %q", installation)
	}
	api, err := client.New(
		client.WithHost("unix:///docker"), // without a meaning, since the function connects
		client.WithDialContext(func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }))
	if err != nil {
		return nil, err
	}
	return &Engine{api: api, owner: installation, logins: logins}, nil
}

// NewWhole uses a Docker in a machine that tugg has made for its steps. They can get all rights over it.
func NewWhole(installation string, dial Dial, logins Logins) (*Engine, error) {
	e, err := New(installation, dial, logins)
	if err != nil {
		return nil, err
	}
	e.whole = true
	return e, nil
}

// Close ends the connection.
func (e *Engine) Close() error { return e.api.Close() }

func (e *Engine) labels(kind engine.Kind, id string) map[string]string {
	return map[string]string{labelOwner: e.owner, labelKind: string(kind), labelID: id}
}

func (e *Engine) mine() client.Filters {
	return client.Filters{}.Add("label", labelOwner+"="+e.owner)
}

func (e *Engine) container(id string) string { return "tugg-" + e.owner + "-" + id }
func (e *Engine) volume(id string) string    { return "tugg-" + e.owner + "-" + id }
func (e *Engine) image(kind engine.Kind, id string) string {
	return "tugg-" + e.owner + "/" + string(kind) + ":" + id
}

var architectures = map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}

// Describe says what Docker offers to containers.
func (e *Engine) Describe(ctx context.Context) (engine.Machine, error) {
	r, err := e.api.Info(ctx, client.InfoOptions{})
	if err != nil {
		return engine.Machine{}, fmt.Errorf("asking Docker about the machine: %w", err)
	}
	info := r.Info
	if info.OSType != "linux" {
		return engine.Machine{}, fmt.Errorf("this Docker runs %s containers; Linux containers are needed", info.OSType)
	}
	arch, ok := architectures[info.Architecture]
	if !ok {
		return engine.Machine{}, fmt.Errorf("the processor architecture %s is not supported", info.Architecture)
	}
	return engine.Machine{ID: info.ID, Architecture: arch, Processors: info.NCPU, Memory: info.MemTotal}, nil
}

// Resolve asks the registry what a tag stands for and fetches that by its checksum, so the
// tags the machine's owner uses stay as they are.
func (e *Engine) Resolve(ctx context.Context, name string) (engine.Image, error) {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return engine.Image{}, fmt.Errorf("the image %q: %w: %w", name, engine.ErrNoImage, err)
	}
	pinned, ok := named.(reference.Canonical)
	if !ok {
		var found client.DistributionInspectResult
		if err := e.asked(ctx, named, func(login string) error {
			found, err = e.api.DistributionInspect(ctx, reference.TagNameOnly(named).String(), client.DistributionInspectOptions{EncodedRegistryAuth: login})
			return err
		}); err != nil {
			return engine.Image{}, fmt.Errorf("asking the registry for %s: %w", name, refused(err))
		}
		if pinned, err = reference.WithDigest(reference.TrimNamed(named), found.Descriptor.Digest); err != nil {
			return engine.Image{}, fmt.Errorf("the image %q: %w", name, err)
		}
	}
	have, err := e.api.ImageInspect(ctx, pinned.String())
	if err == nil && len(have.RepoTags) > 0 {
		// Somebody else has named it, perhaps another tugg, and may remove it before this one is
		// done. One without any name was fetched by its checksum by the machine's owner. It gets
		// none, or it would look like one of tugg's when that is removed.
		err = e.name(ctx, pinned)
	}
	if errdefs.IsNotFound(err) {
		if err := e.asked(ctx, named, func(login string) error { return e.fetch(ctx, pinned, login) }); err != nil {
			return engine.Image{}, fmt.Errorf("fetching %s: %w", name, refused(err))
		}
		have, err = e.api.ImageInspect(ctx, pinned.String())
	}
	if err != nil {
		return engine.Image{}, fmt.Errorf("looking at %s: %w", name, err)
	}
	image := engine.Image{Name: pinned.String()}
	if have.Config != nil {
		image.User = have.Config.User
	}
	return image, nil
}

// refusal is how Docker writes that a registry does not accept a login, or wants one that it did not
// get. Some of its versions have a code for that, and others answer as if they had failed.
var refusal = regexp.MustCompile(`": (unauthorized|denied): |no basic auth credentials`)

// refused tells an answer of the registry from the lack of one.
func refused(err error) error {
	if errdefs.IsNotFound(err) || errdefs.IsUnauthorized(err) || errdefs.IsPermissionDenied(err) || errdefs.IsInvalidArgument(err) ||
		refusal.MatchString(err.Error()) {
		return fmt.Errorf("%w: %w", engine.ErrNoImage, err)
	}
	return err
}

// asked asks a registry with the user's login for it, and then without one, whatever the reason is
// that this failed. A login that is not valid any more must not keep from the user what everybody
// gets, and registries say in many ways that it is not.
func (e *Engine) asked(ctx context.Context, image reference.Named, ask func(login string) error) error {
	l, unread := e.logins(ctx, image.Name())
	var first error
	if l != (engine.Login{}) {
		server := reference.Domain(image)
		if server == "docker.io" {
			server = "https://index.docker.io/v1/"
		}
		login, err := json.Marshal(registry.AuthConfig{Username: l.User, Password: l.Password, IdentityToken: l.Token, ServerAddress: server})
		if err != nil {
			return err
		}
		if first = ask(base64.URLEncoding.EncodeToString(login)); first == nil || ctx.Err() != nil {
			return first
		}
	}
	switch err := ask(""); {
	case err == nil:
		return nil
	case first != nil:
		return first
	case unread != nil:
		return fmt.Errorf("%w (%w)", err, unread)
	default:
		return err
	}
}

// fetch gets an image.
func (e *Engine) fetch(ctx context.Context, image reference.Canonical, login string) error {
	r, err := e.api.ImagePull(ctx, image.String(), client.ImagePullOptions{RegistryAuth: login})
	if err != nil {
		return err
	}
	defer r.Close()
	if err := r.Wait(ctx); err != nil {
		return err
	}
	return e.name(ctx, image)
}

// name gives an image a name of tugg's, by which List finds it, and with which it stays when
// others remove theirs.
func (e *Engine) name(ctx context.Context, image reference.Canonical) error {
	_, err := e.api.ImageTag(ctx, client.ImageTagOptions{Source: image.String(), Target: e.image(engine.KindImage, image.Digest().Encoded())})
	return err
}

// Import makes an image of one file.
func (e *Engine) Import(ctx context.Context, environment, path string, program []byte) error {
	if !engine.ValidID(environment) {
		return fmt.Errorf("not the name of an environment: %q", environment)
	}
	name := e.image(engine.KindEnvironment, environment)
	if _, err := e.api.ImageInspect(ctx, name); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("looking for the environment %s: %w", environment, err)
	}
	var files bytes.Buffer
	w := tar.NewWriter(&files)
	err := w.WriteHeader(&tar.Header{Name: strings.TrimPrefix(path, "/"), Mode: 0o755, Size: int64(len(program)), Typeflag: tar.TypeReg})
	if err == nil {
		_, err = w.Write(program)
	}
	if err := errors.Join(err, w.Close()); err != nil {
		return err
	}
	r, err := e.api.ImageImport(ctx, client.ImageImportSource{Source: &files, SourceName: "-"}, name,
		client.ImageImportOptions{Changes: e.changes(engine.KindEnvironment, environment)})
	if err != nil {
		return fmt.Errorf("importing the environment %s: %w", environment, err)
	}
	defer r.Close()
	if _, err := io.Copy(io.Discard, r); err != nil {
		return fmt.Errorf("importing the environment %s: %w", environment, err)
	}
	// The answer can contain an error although the request succeeded.
	if _, err := e.api.ImageInspect(ctx, name); err != nil {
		return fmt.Errorf("importing the environment %s: %w", environment, err)
	}
	return nil
}

func (e *Engine) changes(kind engine.Kind, id string) []string {
	var all []string
	for name, value := range e.labels(kind, id) {
		all = append(all, "LABEL "+name+"="+value)
	}
	slices.Sort(all)
	return all
}

func (e *Engine) mounts(mounts []engine.Mount) ([]mount.Mount, error) {
	var all []mount.Mount
	for _, m := range mounts {
		if !engine.ValidID(m.Volume) {
			return nil, fmt.Errorf("not the name of a volume: %q", m.Volume)
		}
		all = append(all, mount.Mount{
			Type: mount.TypeVolume, Source: e.volume(m.Volume), Target: m.Path, ReadOnly: m.ReadOnly,
			VolumeOptions: &mount.VolumeOptions{NoCopy: true, Labels: e.labels(engine.KindVolume, m.Volume)},
		})
	}
	return all, nil
}

// create makes a container that runs a command as root, whatever the image says about how it
// is to be used.
func (e *Engine) create(ctx context.Context, kind engine.Kind, id, image string, config *container.Config, host *container.HostConfig) (string, error) {
	config.Image = image
	config.User = "0:0"
	config.WorkingDir = "/"
	config.StopSignal = "SIGTERM"
	config.Healthcheck = &container.HealthConfig{Test: []string{"NONE"}}
	config.Labels = e.labels(kind, id)
	host.CPUShares = share
	r, err := e.api.ContainerCreate(ctx, client.ContainerCreateOptions{Name: e.container(id), Config: config, HostConfig: host})
	return r.ID, err
}

// limited is a limit in Docker's words, for which swap space is a part of the sum.
func limited(m engine.Memory) container.Resources {
	return container.Resources{Memory: m.Limit, MemorySwap: m.Limit + m.Swap}
}

// Where programs look for the limit of memory, with both versions of cgroups.
var limits = []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"}

// masks are the files that a container finds empty when its limit of memory is hidden. A list of one's own
// takes the place of Docker's, which keeps the machine's secrets from a container and depends on the version.
// So a container that never starts tells what is in that.
func (e *Engine) masks(ctx context.Context, image string) (all []string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.masked != nil {
		return e.masked, nil
	}
	item := engine.Item{Kind: engine.KindTalk, ID: "talk-" + strings.ToLower(rand.Text())}
	if _, err := e.create(ctx, item.Kind, item.ID, image, &container.Config{Entrypoint: []string{"/"}}, &container.HostConfig{NetworkMode: "none"}); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, e.Remove(ctx, item)) }()
	r, err := e.api.ContainerInspect(ctx, e.container(item.ID), client.ContainerInspectOptions{})
	if err != nil {
		return nil, err
	}
	if r.Container.HostConfig == nil || len(r.Container.HostConfig.MaskedPaths) == 0 {
		return nil, errors.New("asking Docker what it hides from a container: it does not say")
	}
	e.masked = slices.Concat(r.Container.HostConfig.MaskedPaths, limits)
	return e.masked, nil
}

// Begin creates the container and starts it. The engine lets only one have the name.
func (e *Engine) Begin(ctx context.Context, a engine.Attempt) error {
	if !engine.ValidID(a.ID) {
		return fmt.Errorf("not the name of an attempt: %q", a.ID)
	}
	if len(a.Command) == 0 || a.Memory.Limit <= 0 || a.Processes <= 0 || len(a.Processors) == 0 {
		return fmt.Errorf("the attempt %s has no command or lacks a limit", a.ID)
	}
	mounts, err := e.mounts(a.Mounts)
	if err != nil {
		return err
	}
	image := a.From.Image
	if a.From.Environment != "" {
		image = e.image(engine.KindEnvironment, a.From.Environment)
	}
	var set []string
	for _, p := range a.Processors {
		set = append(set, strconv.Itoa(p))
	}
	network := container.NetworkMode("none")
	if a.Network {
		network = "bridge"
	}
	host := &container.HostConfig{
		Mounts: mounts, NetworkMode: network, LogConfig: logging,
		Resources: limited(a.Memory),
	}
	host.CpusetCpus, host.PidsLimit = strings.Join(set, ","), &a.Processes
	if a.Machine != "" {
		if !e.whole {
			return fmt.Errorf("the attempt %s would get all rights over a machine that is not tugg's alone", a.ID)
		}
		allow(host, a)
	}
	begin := func(image string) (err error) {
		if a.Memory.Hidden && a.Machine == "" {
			if host.MaskedPaths, err = e.masks(ctx, image); err != nil {
				return err
			}
		}
		_, err = e.create(ctx, engine.KindAttempt, a.ID, image, &container.Config{Entrypoint: a.Command[:1], Cmd: a.Command[1:]}, host)
		return err
	}
	err = begin(image)
	if id := engine.ImageID(a.From.Image); id != "" && errdefs.IsNotFound(err) {
		// Whoever removes an image of the same origin can take away the name by which it was fetched.
		err = begin(e.image(engine.KindImage, id))
	}
	switch {
	case errdefs.IsNotFound(err):
		return fmt.Errorf("starting the attempt %s from %s: %w", a.ID, image, engine.ErrUnknown)
	case errdefs.IsConflict(err):
		// It exists. It may have been created without being started, if the connection broke in between.
		state, err := e.state(ctx, a.ID)
		if err != nil {
			return err
		}
		if state.Status != container.StateCreated {
			return nil
		}
	case err != nil:
		return fmt.Errorf("creating the attempt %s: %w", a.ID, err)
	}
	if _, err := e.api.ContainerStart(ctx, e.container(a.ID), client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("starting the attempt %s: %w", a.ID, err)
	}
	return nil
}

// allow gives a container all rights over the machine, and shows it the files there.
func allow(host *container.HostConfig, a engine.Attempt) {
	host.Privileged, host.CgroupnsMode = true, container.CgroupnsModePrivate
	host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeBind, Source: "/", Target: a.Machine, ReadOnly: true, BindOptions: &mount.BindOptions{NonRecursive: true}})
	if a.Memory.Hidden { // Docker hides nothing from such a container, but it can put something in the place
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeBind, Source: "/dev/null", Target: limits[0], ReadOnly: true})
	}
}

func (e *Engine) state(ctx context.Context, attempt string) (*container.State, error) {
	if !engine.ValidID(attempt) {
		return nil, fmt.Errorf("not the name of an attempt: %q", attempt)
	}
	r, err := e.api.ContainerInspect(ctx, e.container(attempt), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil, fmt.Errorf("the attempt %s: %w", attempt, engine.ErrUnknown)
	}
	if err != nil {
		return nil, fmt.Errorf("looking at the attempt %s: %w", attempt, err)
	}
	if r.Container.State == nil {
		return nil, fmt.Errorf("looking at the attempt %s: Docker does not say what state it is in", attempt)
	}
	return r.Container.State, nil
}

func ended(s *container.State) bool {
	return s.Status == container.StateExited || s.Status == container.StateDead
}

// End kills the container.
func (e *Engine) End(ctx context.Context, attempt string) error {
	state, err := e.state(ctx, attempt)
	if err != nil {
		return err
	}
	if ended(state) {
		return nil
	}
	_, err = e.api.ContainerKill(ctx, e.container(attempt), client.ContainerKillOptions{Signal: "KILL"})
	if err != nil {
		// It may have ended in between.
		if state, again := e.state(ctx, attempt); again == nil && ended(state) {
			return nil
		}
		return fmt.Errorf("ending the attempt %s: %w", attempt, err)
	}
	waiting := e.api.ContainerWait(ctx, e.container(attempt), client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case <-waiting.Result:
		return nil
	case err := <-waiting.Error:
		return fmt.Errorf("waiting for the end of the attempt %s: %w", attempt, err)
	}
}

// OutOfMemory reads what Docker has noted. It is told by the kernel at the moment it happens,
// also about a process whose parent goes on.
func (e *Engine) OutOfMemory(ctx context.Context, attempt string) (bool, error) {
	state, err := e.state(ctx, attempt)
	if err != nil {
		return false, err
	}
	if !ended(state) {
		return false, fmt.Errorf("the memory of the attempt %s: %w", attempt, engine.ErrRunning)
	}
	return state.OOMKilled, nil
}

// Limit changes the container's limits. Docker's answer can have a warning, that this kernel does not
// count swap space.
func (e *Engine) Limit(ctx context.Context, attempt string, memory engine.Memory) error {
	if !engine.ValidID(attempt) {
		return fmt.Errorf("not the name of an attempt: %q", attempt)
	}
	limits := limited(memory)
	_, err := e.api.ContainerUpdate(ctx, e.container(attempt), client.ContainerUpdateOptions{Resources: &limits})
	if errdefs.IsNotFound(err) {
		return fmt.Errorf("the attempt %s: %w", attempt, engine.ErrUnknown)
	}
	if err != nil {
		return fmt.Errorf("limiting the attempt %s: %w", attempt, err)
	}
	return nil
}

// Measure asks for one reading.
func (e *Engine) Measure(ctx context.Context, attempt string) (engine.Use, error) {
	if !engine.ValidID(attempt) {
		return engine.Use{}, fmt.Errorf("not the name of an attempt: %q", attempt)
	}
	r, err := e.api.ContainerStats(ctx, e.container(attempt), client.ContainerStatsOptions{})
	if errdefs.IsNotFound(err) {
		return engine.Use{}, fmt.Errorf("the attempt %s: %w", attempt, engine.ErrUnknown)
	}
	if err != nil {
		return engine.Use{}, fmt.Errorf("measuring the attempt %s: %w", attempt, err)
	}
	defer r.Body.Close()
	var s container.StatsResponse
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		return engine.Use{}, fmt.Errorf("measuring the attempt %s: %w", attempt, err)
	}
	// The kernel gives up a file when it needs the space, but for one that exists only in memory, or is
	// not on the disk yet. In its older way of counting, all has other names.
	of := s.MemoryStats.Stats
	held := int64(s.MemoryStats.Usage) - int64(of["file"]) - int64(of["slab_reclaimable"]) + int64(of["shmem"]+of["file_dirty"]+of["file_writeback"])
	if rss, older := of["total_rss"]; older {
		held = int64(rss + of["total_shmem"] + of["total_dirty"] + of["total_writeback"])
	}
	return engine.Use{Memory: max(0, held), Processor: time.Duration(s.CPUStats.CPUUsage.TotalUsage)}, nil
}

// Keep commits the container.
func (e *Engine) Keep(ctx context.Context, attempt, environment string) error {
	if !engine.ValidID(environment) {
		return fmt.Errorf("not the name of an environment: %q", environment)
	}
	state, err := e.state(ctx, attempt)
	if err != nil {
		return err
	}
	if !ended(state) {
		return fmt.Errorf("keeping the attempt %s: %w", attempt, engine.ErrRunning)
	}
	_, err = e.api.ContainerCommit(ctx, e.container(attempt), client.ContainerCommitOptions{
		Reference: e.image(engine.KindEnvironment, environment), Changes: e.changes(engine.KindEnvironment, environment),
	})
	if err != nil {
		return fmt.Errorf("keeping the attempt %s: %w", attempt, err)
	}
	return nil
}

// List asks for everything with tugg's label, and for the images fetched for it.
func (e *Engine) List(ctx context.Context) ([]engine.Item, error) {
	var all []engine.Item
	containers, err := e.api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: e.mine()})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	for _, c := range containers.Items {
		running := c.State != container.StateExited && c.State != container.StateDead
		all = append(all, engine.Item{Kind: engine.Kind(c.Labels[labelKind]), ID: c.Labels[labelID], Running: running})
	}
	images, err := e.api.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing images: %w", err)
	}
	for _, i := range images.Items {
		all = append(all, e.itemsOf(i.Labels, i.RepoTags)...)
	}
	volumes, err := e.api.VolumeList(ctx, client.VolumeListOptions{Filters: e.mine()})
	if err != nil {
		return nil, fmt.Errorf("listing volumes: %w", err)
	}
	for _, v := range volumes.Items {
		all = append(all, engine.Item{Kind: engine.KindVolume, ID: v.Labels[labelID]})
	}
	return all, nil
}

// Weigh asks for the sizes of all volumes, which Docker adds up at that moment. The size of an image includes that
// of the one under it, which is the largest one whose layers it begins with.
func (e *Engine) Weigh(ctx context.Context) ([]engine.Item, error) {
	volumes, err := e.api.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return nil, fmt.Errorf("weighing volumes: %w", err)
	}
	var all []engine.Item
	for _, v := range volumes.Volumes.Items {
		if v.Labels[labelOwner] == e.owner && v.UsageData != nil {
			all = append(all, engine.Item{Kind: engine.KindVolume, ID: v.Labels[labelID], Size: max(0, v.UsageData.Size)})
		}
	}
	listed, err := e.api.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing images: %w", err)
	}
	type image struct {
		items  []engine.Item
		size   int64
		layers []string
		theirs bool // others have named it, and it stays when tugg gives it up
	}
	var images []image
	for _, i := range listed.Items {
		one := image{items: e.itemsOf(i.Labels, i.RepoTags)}
		if len(one.items) == 0 {
			continue
		}
		has, err := e.api.ImageInspect(ctx, i.ID)
		if errdefs.IsNotFound(err) {
			continue // it has just been removed
		}
		if err != nil {
			return nil, fmt.Errorf("weighing an image: %w", err)
		}
		one.size, one.layers = has.Size, has.RootFS.Layers
		one.theirs = slices.ContainsFunc(i.RepoTags, func(tag string) bool { return !strings.HasPrefix(tag, "tugg-"+e.owner+"/") })
		images = append(images, one)
	}
	for _, one := range images {
		var under int64
		for _, other := range images {
			if n := len(other.layers); n < len(one.layers) && slices.Equal(other.layers, one.layers[:n]) {
				under = max(under, other.size)
			}
		}
		for _, item := range one.items {
			if !one.theirs {
				item.Size = max(0, one.size-under)
			}
			all = append(all, item)
		}
	}
	return all, nil
}

// itemsOf says what an image is to tugg, by its labels and names.
func (e *Engine) itemsOf(labels map[string]string, tags []string) (all []engine.Item) {
	if labels[labelOwner] == e.owner {
		// An image whose name was taken away while it was in use stays without one.
		id := labels[labelID]
		named := slices.Contains(tags, e.image(engine.KindEnvironment, id))
		all = append(all, engine.Item{Kind: engine.KindEnvironment, ID: id, Useless: !named})
	}
	for _, tag := range tags {
		if id, ok := strings.CutPrefix(tag, e.image(engine.KindImage, "")); ok {
			all = append(all, engine.Item{Kind: engine.KindImage, ID: id})
		}
	}
	return all
}

// Remove deletes an item.
func (e *Engine) Remove(ctx context.Context, item engine.Item) error {
	if !engine.ValidID(item.ID) {
		return fmt.Errorf("not the name of an item: %q", item.ID)
	}
	var err error
	switch item.Kind {
	case engine.KindAttempt, engine.KindTalk:
		// The volumes are the unnamed ones that an image declares.
		_, err = e.api.ContainerRemove(ctx, e.container(item.ID), client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	case engine.KindEnvironment:
		err = e.removeEnvironment(ctx, item.ID)
	case engine.KindImage:
		err = e.removeImage(ctx, item.ID)
	case engine.KindVolume:
		_, err = e.api.VolumeRemove(ctx, e.volume(item.ID), client.VolumeRemoveOptions{})
	default:
		return fmt.Errorf("not a kind of item: %q", item.Kind)
	}
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("removing the %s %s: %w", item.Kind, item.ID, err)
	}
	return nil
}

// removeEnvironment also deletes images that lost their name because the environment was made
// a second time.
func (e *Engine) removeEnvironment(ctx context.Context, id string) error {
	if err := e.removeName(ctx, e.image(engine.KindEnvironment, id)); err != nil {
		return err
	}
	images, err := e.api.ImageList(ctx, client.ImageListOptions{Filters: e.mine().Add("label", labelID+"="+id)})
	if err != nil {
		return err
	}
	for _, i := range images.Items {
		if _, err := e.api.ImageRemove(ctx, i.ID, client.ImageRemoveOptions{Force: true, PruneChildren: true}); err != nil && !errdefs.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// removeImage takes tugg's name away, and deletes the image if the machine's owner has not
// given it one.
func (e *Engine) removeImage(ctx context.Context, id string) error {
	name := e.image(engine.KindImage, id)
	have, err := e.api.ImageInspect(ctx, name)
	if err != nil {
		return err
	}
	names := []string{name}
	if !slices.ContainsFunc(have.RepoTags, func(tag string) bool { return tag != name }) {
		names = append(names, have.RepoDigests...) // by which it was fetched
	}
	for _, one := range names {
		if err := e.removeName(ctx, one); err != nil {
			return err
		}
	}
	return nil
}

// removeName takes a name away from an image, and deletes it with its last one. Docker refuses
// to delete an image by its ID while others were made from it, whoever has made them. By its
// name, it then keeps the image without listing it, and deletes it together with the last of
// the others.
func (e *Engine) removeName(ctx context.Context, name string) error {
	_, err := e.api.ImageRemove(ctx, name, client.ImageRemoveOptions{Force: true, PruneChildren: true})
	if err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

// NoneRuns is what Find says of a machine that has no Docker, or none that runs.
const NoneRuns = "no running Docker was found"

// Find is a shell script that writes the ways in which Docker is reached on a machine, one per
// line and the best first: "socket" and its path, or "command" and one whose input and output are a
// connection. The command is for an account that may use Docker only through sudo, and may do so
// without a password, and for a machine whose SSH server forwards no sockets.
const Find = `
for s in /var/run/docker.sock "$HOME/.orbstack/run/docker.sock" "$HOME/.docker/run/docker.sock" \
	"$HOME/.colima/default/docker.sock" "${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/docker.sock"; do
	if [ -S "$s" ]; then
		if [ -w "$s" ]; then
			echo "socket $s"
			for d in docker /usr/local/bin/docker /usr/bin/docker; do
				if command -v "$d" >/dev/null; then echo "command $d -H unix://$s system dial-stdio"; break; fi
			done
			exit 0
		fi
		closed=$s
	fi
done
if [ -n "$closed" ]; then
	for d in docker /usr/local/bin/docker /usr/bin/docker; do
		if sudo -n "$d" version >/dev/null 2>&1; then echo "command sudo -n $d system dial-stdio"; exit 0; fi
	done
fi
if [ -n "$closed" ]; then echo "this account may not use the Docker that listens on $closed" >&2
else echo "` + NoneRuns + `" >&2; fi
exit 1
`
