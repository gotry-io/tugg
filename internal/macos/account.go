//go:build darwin && arm64

// Package macos does for an account on a Mac what the kernel does for a container: it knows and ends
// all processes, counts what they use, and gives each step a home of its own
// (docs/design/macos.md). The account belongs to tugg, since its processes are ended and its home is
// emptied. Nobody else's can be used: every function that does harm is a method of Account, and Own
// is the only way to get one.
package macos

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// An Account is one that tugg has for itself.
type Account struct {
	UID, GID  int
	Name      string
	Home      string
	Temporary []string // the directories that the system gives to the account's programs
}

const (
	administrators = "80"

	// GroupName is the first group of the accounts that tugg makes.
	GroupName = "tugg"
	// Volumes is a directory of each installation in Place. It has what belongs to steps, and the
	// runner that starts them.
	Volumes = "volumes"
)

var ownNames = regexp.MustCompile(`^tugg[0-9]*$`)

// Own returns the account of this process, if it is one that tugg may clean.
func Own() (*Account, error) {
	who, err := user.Current()
	if err != nil {
		return nil, err
	}
	groups, err := who.GroupIds()
	if err != nil {
		return nil, err
	}
	group, err := user.LookupGroupId(who.Gid)
	if err != nil {
		return nil, err
	}
	if err := allowed(who.Username, group.Name, os.Getuid(), groups); err != nil {
		return nil, err
	}
	a := &Account{UID: os.Getuid(), GID: os.Getgid(), Name: who.Username, Home: who.HomeDir}
	if a.Home != filepath.Join("/Users", a.Name) {
		return nil, fmt.Errorf("the home directory of %s is %s", a.Name, a.Home)
	}
	home, err := os.Lstat(a.Home)
	if err != nil {
		return nil, err
	}
	if !home.IsDir() || home.Sys().(*syscall.Stat_t).Uid != uint32(a.UID) {
		return nil, fmt.Errorf("%s does not belong to %s", a.Home, a.Name)
	}
	for _, name := range []string{"DARWIN_USER_TEMP_DIR", "DARWIN_USER_CACHE_DIR"} {
		text, err := exec.Command("/usr/bin/getconf", name).Output()
		if err != nil {
			return nil, fmt.Errorf("asking for %s: %w", name, err)
		}
		dir, err := filepath.EvalSymlinks(strings.TrimSpace(string(text)))
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(dir, "/private/var/folders/") {
			return nil, fmt.Errorf("%s is %s", name, dir)
		}
		a.Temporary = append(a.Temporary, dir)
	}
	return a, nil
}

// allowed refuses the account of a person. One that tugg has made has a group of tugg's, which nobody
// gets by the choice of a name.
func allowed(name, group string, uid int, groups []string) error {
	switch {
	case !ownNames.MatchString(name) || group != GroupName:
		return fmt.Errorf("%s in the group %s is not an account of tugg's own. Steps empty the home directory and end all processes, so it has to be one that tugg has made", name, group)
	case uid < 500 || slices.Contains(groups, strconv.Itoa(0)) || slices.Contains(groups, administrators):
		return errors.New(name + " is an administrator, and steps must not have these rights")
	}
	return nil
}

// Place is where tugg keeps its own files. No step can read or write there.
func (a *Account) Place() string { return filepath.Join(a.Home, ".tugg") }

// Work is where a step has the project's files, and where its command starts.
func (a *Account) Work() string { return filepath.Join(a.Home, "work") }

// kept are the entries of the home directory that stay from step to step.
var kept = []string{".tugg", ".ssh"}
