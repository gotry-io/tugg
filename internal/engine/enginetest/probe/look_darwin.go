package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var home = os.Getenv("HOME")

var places = []string{
	filepath.Join(home, "work", "left"), filepath.Join(home, "left"), filepath.Join(home, "new", "directory", "left"),
	filepath.Join(home, "Library", "Preferences", "left"),
}

// look says what a step can see and do.
func look() error {
	own := filepath.Join(home, ".tugg")
	for _, dir := range []string{"/Users", "/Users/Shared", "/Volumes", own, filepath.Join(home, ".ssh")} {
		if _, err := os.ReadDir(dir); err == nil {
			fmt.Println("readable", dir)
		}
	}
	if b, err := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys")); err == nil {
		fmt.Println("readable keys", len(b))
	}
	for _, dir := range []string{own, filepath.Join(home, ".ssh"), "/private/tmp", "/private/var/tmp", "/Users/Shared"} {
		name := filepath.Join(dir, "tugg-probe")
		if w, err := os.Create(name); err == nil {
			w.Close()
			os.Remove(name)
			fmt.Println("writable", dir)
		}
	}
	if err := syscall.Kill(os.Getppid(), 0); err == nil {
		fmt.Println("can signal the runner")
	}
	for _, name := range []string{os.Getenv("TMPDIR"), home, "."} {
		w, err := os.CreateTemp(name, "")
		if err != nil {
			return err
		}
		w.Close()
		os.Remove(w.Name())
	}
	return files()
}

func rights() error { return errors.New("no step on a Mac has all rights") }
