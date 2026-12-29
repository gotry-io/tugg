package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
)

var places = []string{"/work/left", "/etc/left", "/new/directory/left"}

// look says what a step can see and do.
func look() error {
	for _, name := range []string{"/var/run/docker.sock", "/run/docker.sock"} {
		if _, err := os.Lstat(name); err == nil {
			fmt.Println("socket", name)
		}
	}
	for _, name := range []string{"/.tugg/store/x"} {
		if w, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			w.Close()
			fmt.Println("writable", name)
		}
	}
	if fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, 0); err == nil {
		syscall.Close(fd)
		fmt.Println("can watch the network")
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(mounts)) {
		if f := strings.Fields(line); len(f) > 4 {
			fmt.Println("mount", f[4])
		}
	}
	fmt.Println("processors", runtime.NumCPU())
	fmt.Println("account", os.Getuid(), os.Getgid(), os.Getenv("HOME"))
	return files()
}

// rights does what takes all rights over a Linux.
func rights() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP)
	if err != nil {
		return fmt.Errorf("raw packets: %w", err)
	}
	syscall.Close(fd)
	c := exec.Command(self(), "exit", "0")
	c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET | syscall.CLONE_NEWPID | syscall.CLONE_NEWNS}
	if err := c.Run(); err != nil {
		return fmt.Errorf("namespaces: %w", err)
	}
	var files syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		return err
	}
	if files.Max < 1<<19 {
		return fmt.Errorf("one process can open only %d files", files.Max)
	}
	return nil
}
