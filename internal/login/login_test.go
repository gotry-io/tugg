package login

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotry-io/tugg/internal/engine"
)

func TestFind(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("PATH", "/usr/bin:/bin") // as a service has it
	put := func(name, text string) {
		t.Helper()
		name = filepath.Join(home, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	is := func(image string, want engine.Login, problem string) {
		t.Helper()
		got, err := Find(t.Context(), image)
		if got != want || (err == nil) != (problem == "") || err != nil && !strings.Contains(err.Error(), problem) {
			t.Errorf("%s: got %+v, %v; want %+v and %q", image, got, err, want, problem)
		}
	}
	is("ghcr.io/me/app", engine.Login{}, "")

	// "bWU6c2VjOnJldA==" is me:sec:ret.
	put(".docker/config.json", `{"auths": {
		"ghcr.io": {"auth": "bWU6c2VjOnJldA=="},
		"https://index.docker.io/v1/": {"auth": "bWU6aHVi"}, "https://index.docker.io/v1/access-token": {"auth": "bm86bm8="},
		"broken.example.com": {"auth": "%"}, "token.example.com": {"auth": "bWU6", "identitytoken": "t"}, "safe.example.com": {}},
		"credHelpers": {"own.example.com": "own"}}`)
	put(".config/containers/auth.json", `{"auths": {"quay.io": {"auth": "YWxsOjE="}, "quay.io/me/app": {"auth": "b25lOjI="}, "ghcr.io": {"auth": "bm86bm8="}}}`)
	put(".local/bin/docker-credential-own", `#!/bin/sh
[ "$1 $(cat)" = "get own.example.com" ] && echo '{"ServerURL": "x", "Username": "<token>", "Secret": "from own"}'
`)
	is("ghcr.io/me/app", engine.Login{User: "me", Password: "sec:ret"}, "")
	is("docker.io/library/python", engine.Login{User: "me", Password: "hub"}, "")
	is("token.example.com/x", engine.Login{User: "me", Token: "t"}, "")
	is("own.example.com/x", engine.Login{Token: "from own"}, "")
	is("quay.io/me/app", engine.Login{User: "one", Password: "2"}, "")
	is("quay.io/me/other", engine.Login{User: "all", Password: "1"}, "")
	is("safe.example.com/x", engine.Login{}, "")
	is("ghcr.io.example.com/x", engine.Login{}, "")
	is("broken.example.com/x", engine.Login{}, "not a login")

	// A safe of the system has them all.
	put(".docker/config.json", `{"auths": {"ghcr.io": {}}, "credsStore": "safe"}`)
	is("docker.io/library/python", engine.Login{}, "docker-credential-safe is not there")
	put(".local/bin/docker-credential-safe", `#!/bin/sh
case $(cat) in
	ghcr.io) echo '{"Username": "me", "Secret": "safe"}';;
	https://index.docker.io/v1/) echo "credentials not found in native keychain"; exit 1;;
	*) echo "the secret is open sesame"; exit 1;;
esac
`)
	is("ghcr.io/me/app", engine.Login{User: "me", Password: "safe"}, "")
	is("docker.io/library/python", engine.Login{}, "")
	is("closed.example.com/x", engine.Login{}, "exit status 1")
	if _, err := Find(t.Context(), "closed.example.com/x"); strings.Contains(err.Error(), "sesame") {
		t.Errorf("a secret is in %q", err)
	}
	put(".docker/config.json", "no JSON")
	is("quay.io/me/other", engine.Login{User: "all", Password: "1"}, "")
	is("other.example.com/x", engine.Login{}, "config.json")
}
