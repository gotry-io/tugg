package engine

import (
	"slices"
	"testing"
)

func TestImagesOfAMachine(t *testing.T) {
	images := []string{"macos:27.3.1-26C91,tools:27.2.0.0.1", "macos:27.3.1-26C91,xcode:26.4-26E1", "macos:27.3.1-26C91,xcode:27.2-27B52"}
	for name, want := range map[string]bool{
		"macos": true, "xcode:27.2": true, "xcode:26.4": true, images[1]: true,
		"xcode:27": false, "xcode:27.2.1": false, "xcode:": false, "xcode:7.2": false, "": false, "alpine:3.22": false,
		"macos:27.3.1-26C91,xcode:27.2-27B51": false,
	} {
		if got := Offers(images, name); got != want {
			t.Errorf("%q: got %t", name, got)
		}
	}
	if Offers(nil, "macos") {
		t.Error("a machine that is no Mac offers macOS")
	}
	if system, xcodes := Versions(images); system != "27.3.1" || !slices.Equal(xcodes, []string{"26.4", "27.2"}) {
		t.Errorf("the versions are %s and %s", system, xcodes)
	}
	if system, xcodes := Versions(images[:1]); system != "27.3.1" || len(xcodes) != 0 {
		t.Errorf("the versions are %s and %s", system, xcodes)
	}
}
