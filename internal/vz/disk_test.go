package vz

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.img")
	for _, bad := range []struct {
		name string
		size int64
	}{{"", 1 << 30}, {strings.Repeat("n", longest+1), 1 << 30}, {"small", 1 << 20}} {
		if err := NewDisk(path, bad.name, bad.size); err == nil {
			t.Errorf("%+v was made", bad)
		}
	}
	const size = 200 << 30
	if err := NewDisk(path, "tugg-0123456789abcdef", size+5); err != nil {
		t.Fatal(err)
	}
	if err := NewDisk(path, "another", size); err == nil {
		t.Error("the same file was made again")
	}
	if info, err := os.Stat(path); err != nil || info.Size() >= size+5 || info.Size() < size-firstByte {
		t.Errorf("%+v, %v", info, err)
	}
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS can say whether it understands the disk")
	}
	text, err := exec.Command("/usr/bin/hdiutil", "imageinfo", "-plist", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	for _, want := range []string{"tugg-0123456789abcdef", "Apple_APFS", "GUID"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("macOS does not find %s:\n%s", want, text)
		}
	}
}
