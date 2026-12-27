//go:build linux

// Command tugg-runner is the program that tugg puts into containers
// (docs/design/runner.md). People do not start it.
package main

import (
	"fmt"
	"os"

	"github.com/gotry-io/tugg/internal/runner"
)

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 1 && args[0] == "receive":
		err = runner.Receive(runner.Inside, os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "run":
		os.Exit(runner.Run(runner.Inside, os.Stdout, os.Stderr))
	case len(args) == 1 && args[0] == "send":
		err = runner.Send(runner.Inside, os.Stdout)
	case len(args) == 1 && args[0] == "speed":
		_, err = fmt.Printf("%.1f\n", runner.Speed())
	case len(args) > 2 && args[0] == "start":
		var code int
		code, err = runner.Start(args[1], args[2:])
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(code)
	default:
		err = fmt.Errorf("unknown arguments: %q", args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(1)
	}
}
