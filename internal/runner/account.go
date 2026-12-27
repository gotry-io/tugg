package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// An account is what the command runs as.
type account struct {
	uid, gid int
	groups   []uint32
	home     string
}

func (a account) String() string {
	parts := []string{strconv.Itoa(a.uid), strconv.Itoa(a.gid)}
	for _, g := range a.groups {
		parts = append(parts, strconv.FormatUint(uint64(g), 10))
	}
	return strings.Join(parts, ",")
}

func parseAccount(s string) (account, error) {
	var ids []uint32
	for part := range strings.SplitSeq(s, ",") {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return account{}, err
		}
		ids = append(ids, uint32(n))
	}
	if len(ids) < 2 {
		return account{}, errors.New("an account has a user and a group")
	}
	return account{uid: int(ids[0]), gid: int(ids[1]), groups: ids[2:]}, nil
}

// lookUp finds the account an image names: a user, or a user and a group, by name or number.
// It means the same as the USER of a Dockerfile.
func lookUp(name string) (account, error) { return lookUpIn("/etc", name) }

func lookUpIn(etc, name string) (account, error) {
	user, group, hasGroup := strings.Cut(name, ":")
	if user == "" {
		user = "0"
	}
	users, err := entries(filepath.Join(etc, "passwd"), 6)
	if err != nil {
		return account{}, err
	}
	groups, err := entries(filepath.Join(etc, "group"), 3)
	if err != nil {
		return account{}, err
	}
	a := account{home: "/"}
	n, numeric := number(user)
	found := slices.IndexFunc(users, func(e []string) bool { return e[0] == user || numeric && e[2] == user })
	switch {
	case found >= 0:
		e := users[found]
		uid, okUser := number(e[2])
		gid, okGroup := number(e[3])
		if !okUser || !okGroup {
			return account{}, errors.New("its entry in /etc/passwd has no valid numbers")
		}
		a.uid, a.gid, a.home = uid, gid, e[5]
		user = e[0]
	case numeric:
		a.uid = n
	default:
		return account{}, errors.New("/etc/passwd does not have it")
	}
	if hasGroup {
		n, numeric := number(group)
		found := slices.IndexFunc(groups, func(e []string) bool { return e[0] == group || numeric && e[2] == group })
		switch {
		case found >= 0:
			if n, numeric = number(groups[found][2]); !numeric {
				return account{}, errors.New("the group's entry in /etc/group has no valid number")
			}
			a.gid = n
		case numeric:
			a.gid = n
		default:
			return account{}, errors.New("/etc/group does not have the group")
		}
		return a, nil
	}
	for _, e := range groups {
		if gid, ok := number(e[2]); ok && len(e) > 3 && slices.Contains(strings.Split(e[3], ","), user) {
			a.groups = append(a.groups, uint32(gid))
		}
	}
	return a, nil
}

func number(s string) (int, bool) {
	n, err := strconv.ParseUint(s, 10, 31)
	return int(n), err == nil
}

// entries reads a file such as /etc/passwd. Images made from nothing do not have it.
func entries(path string, fields int) ([][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var all [][]string
	for line := range strings.Lines(string(b)) {
		if e := strings.Split(strings.TrimSpace(line), ":"); len(e) >= fields {
			all = append(all, e)
		}
	}
	return all, nil
}
