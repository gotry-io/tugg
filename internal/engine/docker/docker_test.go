package docker

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/moby/moby/client"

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

func TestEngine(t *testing.T) {
	// Two of these tests can run at the same time on one machine.
	e, err := New("test-"+strings.ToLower(rand.Text()[:8]), socket(t))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	follows(t, e)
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
	})
}
