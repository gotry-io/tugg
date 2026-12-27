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
