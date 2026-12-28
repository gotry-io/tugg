// Package login finds the logins for registries of images that docker login and podman login have
// left on this computer (docs/design/steps.md#environment).
package login

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotry-io/tugg/internal/engine"
)

const patience = 10 * time.Second // with a credential helper, which can ask the network

// A file is the format that Docker and Podman have in common.
type file struct {
	Logins map[string]struct {
		Auth  string `json:"auth"`
		Token string `json:"identitytoken"`
	} `json:"auths"`
	Helpers map[string]string `json:"credHelpers"`
	Store   string            `json:"credsStore"`
}

// Find returns the login for an image, whose name begins with its registry. Without one, it is
// empty.
func Find(ctx context.Context, image string) (engine.Login, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return engine.Login{}, err
	}
	docker := os.Getenv("DOCKER_CONFIG")
	if docker == "" {
		docker = filepath.Join(home, ".docker")
	}
	places := []string{filepath.Join(docker, "config.json"), filepath.Join(home, ".config", "containers", "auth.json")}
	if own := os.Getenv("XDG_RUNTIME_DIR"); own != "" {
		places = append(places, filepath.Join(own, "containers", "auth.json"))
	}
	var problems []error
	for _, place := range places {
		b, err := os.ReadFile(place)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var f file
		if err == nil {
			err = json.Unmarshal(b, &f)
		}
		var l engine.Login
		if err == nil {
			l, err = f.find(ctx, image, home)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("the login in %s cannot be read: %w", place, err))
		} else if l != (engine.Login{}) {
			return l, nil
		}
	}
	return engine.Login{}, errors.Join(problems...)
}

// names are what a login for an image can be filed under, the most exact first. Podman has logins
// for a part of a registry, and Docker has an old name for its own.
func names(image string) []string {
	var all []string
	for at := image; ; {
		all = append(all, at)
		i := strings.LastIndex(at, "/")
		if i < 0 {
			break
		}
		at = at[:i]
	}
	if all[len(all)-1] == "docker.io" {
		all = append(all, "index.docker.io/v1", "index.docker.io")
	}
	return all
}

func (f file) find(ctx context.Context, image, home string) (engine.Login, error) {
	for _, want := range names(image) {
		for name, l := range f.Logins {
			if plain(name) != want || l.Auth == "" && l.Token == "" {
				continue
			}
			text, err := base64.StdEncoding.DecodeString(l.Auth)
			user, password, ok := strings.Cut(string(text), ":")
			if err != nil || !ok && l.Token == "" {
				return engine.Login{}, fmt.Errorf("what it has for %s is not a login", name)
			}
			return engine.Login{User: user, Password: strings.TrimRight(password, "\x00"), Token: l.Token}, nil
		}
		for name, helper := range f.Helpers {
			if plain(name) == want {
				return ask(ctx, helper, name, home)
			}
		}
	}
	if f.Store == "" {
		return engine.Login{}, nil
	}
	registry, _, _ := strings.Cut(image, "/")
	if registry == "docker.io" {
		registry = "https://index.docker.io/v1/"
	}
	return ask(ctx, f.Store, registry, home)
}

func plain(name string) string {
	name = strings.TrimPrefix(strings.TrimPrefix(name, "https://"), "http://")
	return strings.TrimSuffix(name, "/")
}

// ask runs a credential helper, which keeps logins in a safe of the system or gets them elsewhere.
func ask(ctx context.Context, helper, registry, home string) (engine.Login, error) {
	name := "docker-credential-" + helper
	if strings.ContainsRune(name, filepath.Separator) {
		return engine.Login{}, fmt.Errorf("%q is not a credential helper", helper)
	}
	// A service has a shorter PATH than a terminal, and a helper needs one too.
	places := append(filepath.SplitList(os.Getenv("PATH")), "/usr/local/bin", "/opt/homebrew/bin",
		filepath.Join(home, ".docker", "bin"), filepath.Join(home, ".orbstack", "bin"), filepath.Join(home, ".local", "bin"),
		"/Applications/Docker.app/Contents/Resources/bin")
	program := ""
	for _, dir := range places {
		if found, err := exec.LookPath(filepath.Join(dir, name)); err == nil && filepath.IsAbs(found) {
			program = found
			break
		}
	}
	if program == "" {
		return engine.Login{}, fmt.Errorf("%s is not there", name)
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	c := exec.CommandContext(ctx, program, "get")
	c.Stdin = strings.NewReader(registry)
	c.Env = append(os.Environ(), "PATH="+strings.Join(places, string(filepath.ListSeparator)))
	c.WaitDelay = time.Second
	var out, complaint bytes.Buffer
	c.Stdout, c.Stderr = &out, &complaint
	if err := c.Run(); err != nil {
		if strings.Contains(out.String()+complaint.String(), "credentials not found") { // as all of them say it
			return engine.Login{}, nil
		}
		return engine.Login{}, fmt.Errorf("%s: %w", name, err) // what it wrote may be secret
	}
	var answer struct{ Username, Secret string }
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
		return engine.Login{}, fmt.Errorf("%s does not answer with a login", name)
	}
	if answer.Username == "<token>" {
		return engine.Login{Token: answer.Secret}, nil
	}
	return engine.Login{User: answer.Username, Password: answer.Secret}, nil
}
