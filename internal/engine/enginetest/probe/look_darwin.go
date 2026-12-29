package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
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

// rights does what only an administrator can, to a Mac that is the step's own.
func rights() error {
	const job = "/Library/LaunchDaemons/com.example.tugg-probe.plist"
	if err := os.WriteFile("job", []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>Label</key><string>com.example.tugg-probe</string>
<key>ProgramArguments</key><array><string>/usr/bin/touch</string><string>/Library/tugg-probe</string></array>
<key>RunAtLoad</key><true/></dict></plist>
`), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"route", "-n", "add", "-net", "198.51.100.0/24", "127.0.0.1"},
		{"install", "-o", "root", "-g", "wheel", "-m", "644", "job", job},
		{"launchctl", "bootstrap", "system", job},
	} {
		if text, err := exec.Command("sudo", append([]string{"-n"}, args...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", args[0], err, text)
		}
	}
	for range 100 {
		if _, err := os.Stat("/Library/tugg-probe"); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the service has not run")
}
