//go:build darwin && arm64

package macos

import (
	"os/user"
	"testing"
)

// What steps do to an account must not happen to a person's.
func TestWhoseAccount(t *testing.T) {
	for name, one := range map[string]struct {
		uid    int
		group  string
		groups []string
		want   bool
	}{
		"tugg":     {502, "tugg", []string{"501", "12", "61"}, true},
		"tugg2":    {503, "tugg", []string{"501"}, true},
		"me":       {501, "tugg", []string{"501"}, false},
		"tuggle":   {501, "tugg", []string{"501"}, false},
		"tugg-old": {501, "tugg", []string{"501"}, false},
		"":         {502, "tugg", []string{"501"}, false},
		"tugg3":    {502, "tugg", []string{"501", "80"}, false}, // an administrator
		"tugg4":    {502, "tugg", []string{"0"}, false},
		"tugg5":    {0, "tugg", []string{"501"}, false},
		"tugg6":    {200, "tugg", []string{"501"}, false},  // one of the system
		"tugg7":    {502, "staff", []string{"20"}, false},  // a person with this name
		"tugg8":    {502, "staff", []string{"501"}, false}, // who is in the group as well
	} {
		if err := allowed(name, one.group, one.uid, one.groups); (err == nil) != one.want {
			t.Errorf("%q with the number %d in %v: %v", name, one.uid, one.groups, err)
		}
	}
	who, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if own, err := Own(); err == nil && !ownNames.MatchString(who.Username) {
		t.Errorf("the account of %s is taken for %+v", who.Username, own)
	}
}
