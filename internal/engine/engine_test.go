package engine

import (
	"slices"
	"testing"
)

func TestImagesOfAMachine(t *testing.T) {
	images := []string{"macos:27.3.1-26C91,tools:27.2.0.0.1", "macos:27.3.1-26C91,xcode:26.4-26E1", "macos:27.3.1-26C91,xcode:27.2-27B52"}
	for name, want := range map[string]bool{
		"macos": true, "xcode:27.2": true, "xcode:26.4": true, "xcode": true, images[1]: true,
		"xcode:27": false, "xcode:27.2.1": false, "xcode:": false, "xcode:7.2": false, "": false, "alpine:3.22": false,
		"macos:27.3.1-26C91,xcode:27.2-27B51": false,
	} {
		if got := Offers(images, name); got != want {
			t.Errorf("%q: got %t", name, got)
		}
	}
	if Offers(images[:1], "xcode") {
		t.Error("the Command Line Tools count as an Xcode")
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

func TestImagesOfMachines(t *testing.T) {
	small, original := "macos:27.3.1-26C91,xcode:27.2-27B52,machine", "macos:27.3.1-26C91,xcode:27.2-27B52,machine,sip"
	for name, want := range map[string][2]bool{
		"macos": {true, true}, "xcode:27.2": {true, true}, "macos,sip": {false, true}, "xcode:27.2,sip": {false, true}, "xcode": {true, true}, "xcode,sip": {false, true},
		"xcode:27,sip": {false, false}, "sip": {false, true}, "macos,": {false, false}, "macos,machine": {false, false}, small: {true, false}, original: {false, true},
	} {
		if got := [2]bool{Offers([]string{small}, name), Offers([]string{original}, name)}; got != want {
			t.Errorf("%q: got %v, want %v", name, got, want)
		}
	}
	if system, xcodes := Versions([]string{"macos:27.3.1-26C91,tools:27.2,machine", small, original}); system != "27.3.1" || !slices.Equal(xcodes, []string{"27.2"}) {
		t.Errorf("the versions are %s and %s", system, xcodes)
	}
}
