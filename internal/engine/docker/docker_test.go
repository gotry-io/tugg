package docker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/enginetest"
)

// socket is the Docker of this machine.
func socket(t *testing.T) string {
	path := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if path == "" {
		path = "/var/run/docker.sock"
	}
	if _, err := os.Stat(path); err != nil {
		t.Skipf("Docker does not run here: %v", err)
	}
	return path
}

func nobody(context.Context, string) (engine.Login, error) { return engine.Login{}, nil }

// TUGG_TEST_THROUGH is a command that connects to the Docker of another machine, such as
// "ssh nas.example.com sudo -n docker system dial-stdio". Then the test is about that one. TUGG_TEST_WHOLE=1
// says that it is in a virtual machine for nothing else.
func TestEngine(t *testing.T) {
	var at string
	if through := strings.Fields(os.Getenv("TUGG_TEST_THROUGH")); len(through) > 0 {
		at = throughCommand(t, through[0], through[1:]...)
	} else {
		at = socket(t)
	}
	// Two of these tests can run at the same time on one machine.
	make := New
	if os.Getenv("TUGG_TEST_WHOLE") != "" {
		make = NewWhole
	}
	e, err := make("test-"+strings.ToLower(rand.Text()[:8]), Socket(at), nobody)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	follows(t, e)
}

// A coordinator can be killed after Docker has made a container and before it is started.
// Following such an attempt must not wait for an end that never comes.
func TestAnAttemptThatWasNotStarted(t *testing.T) {
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), Socket(socket(t)), nobody)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	empty := engine.Item{Kind: engine.KindEnvironment, ID: "empty"}
	item := engine.Item{Kind: engine.KindAttempt, ID: "a1"}
	defer func() {
		for _, one := range []engine.Item{item, empty} {
			if err := e.Remove(context.Background(), one); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := e.Import(ctx, empty.ID, "/program", []byte("nothing")); err != nil {
		t.Fatal(err)
	}
	config := &container.Config{Entrypoint: []string{"/program"}}
	if _, err := e.create(ctx, engine.KindAttempt, item.ID, e.image(engine.KindEnvironment, empty.ID), config, &container.HostConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Follow(ctx, item.ID, "", func(engine.Entry) error { return nil }); !errors.Is(err, engine.ErrUnknown) {
		t.Errorf("following it: %v", err)
	}
}

// A list of what a container does not see takes the place of Docker's own. So that has to be in it.
func TestAHiddenLimitUncoversNothing(t *testing.T) {
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), Socket(socket(t)), nobody)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	defer func() {
		left, err := e.List(context.Background())
		if err != nil || len(left) != 3 { // the two attempts and their environment
			t.Errorf("on the worker are %+v, %v", left, err)
		}
		for _, one := range left {
			if err := e.Remove(context.Background(), one); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := e.Import(ctx, "empty", "/program", []byte("nothing")); err != nil {
		t.Fatal(err)
	}
	masked := func(id string, hidden bool) []string {
		a := engine.Attempt{
			ID: id, From: engine.Source{Environment: "empty"}, Command: []string{"/program"},
			Memory: engine.Memory{Limit: 64 << 20, Hidden: hidden}, Processors: []int{0}, Processes: 10,
		}
		_ = e.Begin(ctx, a) // it is made, and cannot start
		r, err := e.api.ContainerInspect(ctx, e.container(id), client.ContainerInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r.Container.HostConfig.MaskedPaths
	}
	usual, hidden := masked("a1", false), masked("a2", true)
	if len(usual) == 0 || !slices.Equal(hidden, slices.Concat(usual, limits)) {
		t.Errorf("Docker hides %q, and with the limit it is %q", usual, hidden)
	}
}

// Images that are not tugg's can be made from one that was fetched for it.
func TestAnImageThatOthersUse(t *testing.T) {
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), Socket(socket(t)), nobody)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	check := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	fetched := engine.Item{Kind: engine.KindImage, ID: strings.Repeat("0", 64)}
	made := engine.Item{Kind: engine.KindEnvironment, ID: "made"}
	check("making an image", e.Import(ctx, made.ID, "/program", []byte(rand.Text())))
	_, err = e.api.ImageTag(ctx, client.ImageTagOptions{Source: e.image(made.Kind, made.ID), Target: e.image(fetched.Kind, fetched.ID)})
	check("naming it like one that was fetched", err)
	image, err := e.api.ImageInspect(ctx, e.image(fetched.Kind, fetched.ID))
	check("looking at it", err)
	_, err = e.api.ImageRemove(ctx, e.image(made.Kind, made.ID), client.ImageRemoveOptions{})
	check("taking the other name away", err)

	other := "other-" + e.owner
	_, err = e.create(ctx, engine.KindAttempt, "a1", e.image(fetched.Kind, fetched.ID), &container.Config{Entrypoint: []string{"/program"}}, &container.HostConfig{})
	check("making a container", err)
	_, err = e.api.ContainerCommit(ctx, e.container("a1"), client.ContainerCommitOptions{Reference: other, Changes: []string{"LABEL tugg="}})
	check("making another image from it", err)
	defer func() {
		if _, err := e.api.ImageRemove(context.Background(), other, client.ImageRemoveOptions{PruneChildren: true}); err != nil {
			t.Error(err)
		}
		if _, err := e.api.ImageInspect(context.Background(), image.ID); !errdefs.IsNotFound(err) {
			t.Errorf("the image is still there when nobody uses it: %v", err)
		}
	}()
	check("removing the container", e.Remove(ctx, engine.Item{Kind: engine.KindAttempt, ID: "a1"}))
	check("removing the image", e.Remove(ctx, fetched))
	if left, err := e.List(ctx); err != nil || len(left) > 0 {
		t.Errorf("still there: %+v, %v", left, err)
	}
}

// Two installations of tugg can use one machine. What one removes, the other still has.
func TestTwoInstallations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var both []*Engine
	for range 2 {
		e, err := New("test-"+strings.ToLower(rand.Text()[:8]), Socket(socket(t)), nobody)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		both = append(both, e)
	}
	leave := func(e *Engine) {
		t.Helper()
		all, err := e.List(ctx)
		for _, item := range all {
			err = errors.Join(err, e.Remove(ctx, item))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	name := os.Getenv("TUGG_TEST_IMAGE")
	if name == "" {
		name = "alpine:3.22"
	}
	name = name[:strings.LastIndex(name, ":")] + ":3.21.3" // which no other test uses
	image, err := both[0].Resolve(ctx, name)
	if err != nil {
		t.Skipf("no image from a registry: %v", err)
	}
	if again, err := both[1].Resolve(ctx, name); err != nil || again != image {
		t.Fatalf("the other gets %+v, %v; want %+v", again, err, image)
	}
	leave(both[0])
	attempt := engine.Attempt{ID: "a1", From: engine.Source{Image: image.Name}, Command: []string{"true"}, Memory: engine.Memory{Limit: 64 << 20}, Processes: 16, Processors: []int{0}}
	if err := both[1].Begin(ctx, attempt); err != nil {
		t.Errorf("after the first one left: %v", err)
	}
	// Its name can be taken away while the image stays, by somebody who removes another one.
	if _, err := both[1].api.ImageRemove(ctx, image.Name, client.ImageRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
		t.Fatal(err)
	}
	attempt.ID = "a2"
	if err := both[1].Begin(ctx, attempt); err != nil {
		t.Errorf("without the name it was fetched by: %v", err)
	}
	leave(both[1])
	if _, err := both[1].api.ImageInspect(ctx, image.Name); !errdefs.IsNotFound(err) {
		t.Errorf("after both left, the image is still there: %v", err)
	}
}

// Docker keeps an image without a name while a container runs from it, and lists it for good.
func TestAnEnvironmentThatLostItsName(t *testing.T) {
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), Socket(socket(t)), nobody)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	check := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	name := os.Getenv("TUGG_TEST_IMAGE")
	if name == "" {
		name = "alpine:3.22"
	}
	image, err := e.Resolve(ctx, name)
	check("fetching an image", err)
	made := engine.Item{Kind: engine.KindEnvironment, ID: "made"}
	attempt := engine.Item{Kind: engine.KindAttempt, ID: "a1"}
	defer func() {
		all, err := e.List(context.Background())
		for _, one := range all {
			err = errors.Join(err, e.Remove(context.Background(), one))
		}
		if left, again := e.List(context.Background()); err != nil || again != nil || len(left) > 0 {
			t.Errorf("still there: %+v, %v, %v", left, err, again)
		}
	}()
	run := func(image string) {
		t.Helper()
		_, err := e.create(ctx, engine.KindAttempt, attempt.ID, image, &container.Config{Entrypoint: []string{"sleep", "60"}}, &container.HostConfig{NetworkMode: "none"})
		check("creating a container", err)
		_, err = e.api.ContainerStart(ctx, e.container(attempt.ID), client.ContainerStartOptions{})
		check("starting it", err)
	}
	keep := func() {
		t.Helper()
		run(image.Name)
		check("ending it", e.End(ctx, attempt.ID))
		check("keeping it", e.Keep(ctx, attempt.ID, made.ID))
		check("removing it", e.Remove(ctx, attempt))
	}
	usable := func() bool {
		t.Helper()
		all, err := e.List(ctx)
		check("listing", err)
		return slices.Contains(all, made)
	}
	keep()
	if !usable() {
		t.Error("it is not there after it was made")
	}
	run(e.image(made.Kind, made.ID))
	_, err = e.api.ImageRemove(ctx, e.image(made.Kind, made.ID), client.ImageRemoveOptions{Force: true})
	check("taking its name away", err)
	check("removing the container", e.Remove(ctx, attempt))
	if usable() {
		t.Error("it is listed as if something could begin from it")
	}
	if left, err := e.List(ctx); err != nil || !slices.ContainsFunc(left, func(i engine.Item) bool { return i.Kind == made.Kind && i.ID == made.ID }) {
		t.Errorf("it takes up space, and is not listed at all: %+v, %v", left, err)
	}
	keep()
	if !usable() {
		t.Error("it is not there after it was made again")
	}
}

// follows runs the tests that every engine has to pass.
func follows(t *testing.T, e *Engine) {
	t.Cleanup(func() { // after the one of the tests, which removes everything that List names
		images, err := e.api.ImageList(context.Background(), client.ImageListOptions{All: true, Filters: e.mine()})
		if err != nil || len(images.Items) > 0 {
			t.Errorf("images that List does not name are left: %+v, %v", images.Items, err)
		}
	})
	enginetest.Test(t, e, enginetest.Outside{
		Stop: func(ctx context.Context, attempt string) error {
			_, err := e.api.ContainerStop(ctx, e.container(attempt), client.ContainerStopOptions{})
			return err
		},
		Start: func(ctx context.Context, attempt string) error {
			_, err := e.api.ContainerStart(ctx, e.container(attempt), client.ContainerStartOptions{})
			return err
		},
		Whole: e.whole,
	})
}

// TUGG_TEST_REGISTRY_IMAGE names the registry's image elsewhere, like TUGG_TEST_IMAGE.
func TestAnImageThatNeedsALogin(t *testing.T) {
	var mine engine.Login
	var unread error
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), Socket(socket(t)), func(context.Context, string) (engine.Login, error) { return mine, unread })
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	check := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	defer func() {
		all, err := e.List(context.Background())
		for _, one := range all {
			err = errors.Join(err, e.Remove(context.Background(), one))
		}
		if err != nil {
			t.Error(err)
		}
	}()
	name := os.Getenv("TUGG_TEST_REGISTRY_IMAGE")
	if name == "" {
		name = "registry:3"
	}
	image, err := e.Resolve(ctx, name)
	if err != nil {
		t.Skipf("no image from a registry: %v", err)
	}
	const hash = `$2y$05$oX8jZflbkz080gS.xWsE5eshNyyOCdQK1LAZHCjywuS65/Q7DSoaC`
	port := network.MustParsePort("5000/tcp")
	_, err = e.create(ctx, engine.KindAttempt, "registry", image.Name, &container.Config{
		Entrypoint: []string{"sh", "-c", "echo 'me:" + hash + "' > /logins && exec registry serve /etc/distribution/config.yml"},
		Env:        []string{"REGISTRY_AUTH=htpasswd", "REGISTRY_AUTH_HTPASSWD_REALM=test", "REGISTRY_AUTH_HTPASSWD_PATH=/logins", "OTEL_TRACES_EXPORTER=none"},
	}, &container.HostConfig{PortBindings: network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1")}}}})
	check("making a registry", err)
	_, err = e.api.ContainerStart(ctx, e.container("registry"), client.ContainerStartOptions{})
	check("starting it", err)
	seen, err := e.api.ContainerInspect(ctx, e.container("registry"), client.ContainerInspectOptions{})
	check("looking at it", err)
	// Docker talks to a registry on its own machine without encryption.
	private := "127.0.0.1:" + seen.Container.NetworkSettings.Ports[port][0].HostPort + "/private:1"

	made := engine.Item{Kind: engine.KindEnvironment, ID: "made"}
	check("making an image", e.Import(ctx, made.ID, "/program", []byte(rand.Text())))
	_, err = e.api.ImageTag(ctx, client.ImageTagOptions{Source: e.image(made.Kind, made.ID), Target: private})
	check("naming it", err)
	login, err := json.Marshal(registry.AuthConfig{Username: "me", Password: "secret"})
	check("writing the login", err)
	for { // until the registry listens
		var r client.ImagePushResponse
		if r, err = e.api.ImagePush(ctx, private, client.ImagePushOptions{RegistryAuth: base64.URLEncoding.EncodeToString(login)}); err == nil {
			err = r.Wait(ctx)
		}
		if err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	check("sending it to the registry", err)
	_, err = e.api.ImageRemove(ctx, private, client.ImageRemoveOptions{})
	check("removing it here", err)
	check("removing it here", e.Remove(ctx, made))

	if _, err := e.Resolve(ctx, private); !errors.Is(err, engine.ErrNoImage) {
		t.Errorf("without a login: %v", err)
	}
	unread = errors.New("the login is in a safe")
	if _, err := e.Resolve(ctx, private); !errors.Is(err, engine.ErrNoImage) || !errors.Is(err, unread) {
		t.Errorf("with one that cannot be read: %v", err)
	}
	unread, mine = nil, engine.Login{User: "me", Password: "wrong"}
	if _, err := e.Resolve(ctx, private); !errors.Is(err, engine.ErrNoImage) || strings.Contains(err.Error(), "wrong") {
		t.Errorf("with a wrong login: %v", err)
	}
	if _, err := e.Resolve(ctx, name); err != nil {
		t.Errorf("an image for everyone, with a wrong login: %v", err)
	}
	mine.Password = "secret"
	if got, err := e.Resolve(ctx, private); err != nil || !strings.Contains(got.Name, "/private@sha256:") {
		t.Errorf("with the login: %+v, %v", got, err)
	}
}

// Registries and versions of Docker say in different ways that a login is wrong. In each of them an
// image for everyone is fetched all the same, and one that is not for everyone is refused.
func TestAWrongLogin(t *testing.T) {
	const digest = "sha256:4bcff63911fcb4448bd4fdacec207030997caf25e9bea4045fa6c8c44de311d1"
	refusals := map[string]struct {
		code int
		text string
		over bool // whether asking again can help
	}{
		"Docker 29 and Docker Hub":   {401, `Head "https://registry-1.docker.io/v2/me/app/manifests/1": unauthorized: incorrect username or password`, false},
		"Docker 28.0 and Docker Hub": {500, `Head "https://registry-1.docker.io/v2/me/app/manifests/1": unauthorized: incorrect username or password`, false},
		"Docker 28.0 and GitHub":     {500, `Head "https://ghcr.io/v2/me/app/manifests/1": denied: denied`, false},
		"Quay after some tries":      {429, `Head "https://quay.io/v2/me/app/manifests/1": toomanyrequests: Too many login attempts.`, true},
		"no answer":                  {500, `Get "https://registry.example.com/v2/": net/http: request canceled while waiting for connection`, true},
	}
	for name, refusal := range refusals {
		for _, everyone := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, for everyone %v", name, everyone), func(t *testing.T) {
				mux := http.NewServeMux()
				answer := func(w http.ResponseWriter, code int, v any) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(code)
					_ = json.NewEncoder(w).Encode(v)
				}
				mux.HandleFunc("GET /{version}/distribution/{name...}", func(w http.ResponseWriter, r *http.Request) {
					switch login, _ := base64.URLEncoding.DecodeString(r.Header.Get("X-Registry-Auth")); {
					case strings.Contains(string(login), "old"):
						answer(w, refusal.code, map[string]string{"message": refusal.text})
					case everyone:
						answer(w, http.StatusOK, map[string]any{"Descriptor": map[string]string{"digest": digest}})
					default:
						answer(w, http.StatusUnauthorized, map[string]string{"message": "unauthorized: authentication required"})
					}
				})
				mux.HandleFunc("GET /{version}/images/{name...}", func(w http.ResponseWriter, _ *http.Request) {
					answer(w, http.StatusOK, map[string]any{"Id": digest})
				})
				mux.HandleFunc("POST /{version}/images/{name...}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
				e := pretend(t, mux, func(context.Context, string) (engine.Login, error) {
					return engine.Login{User: "me", Password: "old"}, nil
				})
				got, err := e.Resolve(t.Context(), "registry.example.com/me/app:1")
				switch {
				case everyone && (err != nil || !strings.HasSuffix(got.Name, digest)):
					t.Errorf("got %+v, %v", got, err)
				case !everyone && (err == nil || errors.Is(err, engine.ErrNoImage) == refusal.over || !strings.Contains(err.Error(), refusal.text)):
					t.Errorf("got %+v, %v", got, err)
				}
			})
		}
	}
}
