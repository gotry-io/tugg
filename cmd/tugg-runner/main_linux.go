package main

import (
	"fmt"
	"os"

	"github.com/gotry-io/tugg/internal/runner"
	"github.com/gotry-io/tugg/internal/virtual/guest"
)

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case runner.IsFilter(os.Args[0]):
		err = runner.Filter(os.Args)
	case len(args) == 1 && args[0] == "receive":
		err = runner.Receive(runner.Inside, os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "run":
		os.Exit(runner.Run(runner.Inside, os.Stdout, os.Stderr))
	case len(args) == 1 && args[0] == "send":
		err = runner.Send(runner.Inside, os.Stdout)
	case len(args) == 1 && args[0] == "speed":
		_, err = fmt.Printf("%.1f\n", runner.Speed())
	case len(args) > 1 && args[0] == "weigh":
		err = runner.Weigh(args[1:], os.Stdout)
	case len(args) > 2 && (args[0] == "start" || args[0] == runner.WithAllRights):
		var code int
		code, err = runner.Start(args[1], args[0] == runner.WithAllRights, args[2:])
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(code)
	case len(args) == 1 && args[0] == "machine": // it is the first program of a virtual machine
		if err := guest.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "tugg:", err)
		}
		guest.Off()
	default:
		err = fmt.Errorf("unknown arguments: %q", args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(1)
	}
}
