package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	programs   = Machine + "/usr/local/bin"
	filters    = "/usr/sbin" // where the machine has those with which Docker leads packets to containers
	plugins    = "/usr/local/libexec/docker/cli-plugins"
	dockerTime = 30 * time.Second
	ownBridge  = "docker0"
	ownGroup   = "step" // of the runner, the command and the Docker, beside the groups of its containers
)

// docker starts the step's own Docker. All its processes, files and packets are those of this container.
func (c *container) docker(p Places) error {
	if first() {
		return fmt.Errorf("this kernel counts what a container uses in a way that is too old for that")
	}
	if err := divide(); err != nil {
		return fmt.Errorf("the container's group of processes: %w", err)
	}
	c.divided = true
	at := filepath.Join(p.Attempt, "docker")
	bin, temporary := filepath.Join(at, "bin"), filepath.Join(at, "tmp")
	if err := errors.Join(os.MkdirAll(bin, 0o755), os.MkdirAll(temporary, 0o700)); err != nil {
		return err
	}
	// These programs need the libraries of the machine. The runner goes there, and turns into them.
	self, err := os.Executable()
	if err != nil {
		return err
	}
	all, err := fs.Glob(os.DirFS(Machine+filters), "*tables*")
	if err != nil {
		return err
	}
	for _, name := range all {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			return err
		}
	}
	socket := "/var/run/docker.sock"
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		return err
	}
	settings, err := json.Marshal(map[string]any{
		"data-root": filepath.Join(at, "data"), "exec-root": filepath.Join(at, "run"), "pidfile": filepath.Join(at, "pid"),
		"hosts": []string{"unix://" + socket}, "log-level": "warn",
	})
	if err != nil {
		return err
	}
	file := filepath.Join(at, "settings.json")
	if err := os.WriteFile(file, settings, 0o644); err != nil {
		return err
	}
	docker := exec.Command(filepath.Join(programs, "dockerd"), "--config-file", file)
	docker.Env = append(os.Environ(), "PATH="+strings.Join([]string{bin, programs, os.Getenv("PATH")}, ":"), "TMPDIR="+temporary)
	if _, set := os.LookupEnv("SSL_CERT_FILE"); !set { // the image can have no certificates
		docker.Env = append(docker.Env, "SSL_CERT_FILE="+Machine+"/etc/ssl/certs/ca-certificates.crt")
	}
	docker.Dir = "/"
	docker.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if _, err := StartDocker(docker, socket, filepath.Join(at, "log"), dockerTime); err != nil {
		return err
	}
	if err := os.Chmod(socket, 0o666); err != nil { // the command can run as anybody
		return err
	}
	if _, err := exec.LookPath("docker"); err == nil {
		return nil // the image has the one it wants
	}
	for from, to := range map[string]string{filepath.Join(programs, "docker"): "/usr/local/bin/docker", Machine + plugins: plugins} {
		if _, err := os.Lstat(to); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(from, to); err != nil {
			return err
		}
	}
	return nil
}

// divide makes a group for this process and its children below that of the container. The kernel lets
// a group have either processes or limited groups below it, and Docker makes those for its containers.
func divide() error {
	if err := os.Mkdir(cgroup+ownGroup, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(cgroup+ownGroup+"/cgroup.procs", []byte("0"), 0); err != nil {
		return err
	}
	b, err := os.ReadFile(cgroup + "cgroup.controllers")
	if err != nil {
		return err
	}
	var give []string
	for _, one := range strings.Fields(string(b)) {
		give = append(give, "+"+one)
	}
	return os.WriteFile(cgroup+"cgroup.subtree_control", []byte(strings.Join(give, " ")), 0)
}

// IsFilter says whether this program was started by the name of one that Docker needs from the machine.
func IsFilter(name string) bool { return strings.Contains(filepath.Base(name), "tables") }

// Filter turns this process into that program. It returns only if that fails.
func Filter(args []string) error {
	if err := syscall.Chroot(Machine); err != nil {
		return err
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	path := filepath.Join(filters, filepath.Base(args[0]))
	return fmt.Errorf("%s: %w", path, syscall.Exec(path, args, os.Environ()))
}
