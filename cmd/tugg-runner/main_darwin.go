//go:build arm64

package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/gotry-io/tugg/internal/engine/mac/sandbox"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/runner"
)

func main() {
	args := os.Args[1:]
	var err error
	var c runner.Confines
	switch {
	case len(args) == 3 && args[0] == site.Word:
		err = sandbox.Serve(args[1], args[2], os.Stdin, os.Stdout)
	case len(args) > 2 && args[0] == "start":
		var code int
		code, err = runner.Start(args[1], args[2:])
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(code)
	case len(args) != 2:
		err = fmt.Errorf("unknown arguments: %q", args)
	default:
		// The engine adds where things are, which every container has at the same place.
		if err = json.Unmarshal([]byte(args[1]), &c); err != nil {
			break
		}
		switch args[0] {
		case "receive":
			err = runner.Receive(c.Places, os.Stdin, os.Stdout)
		case "run":
			os.Exit(runner.Run(c, os.Stdin, os.Stdout, os.Stderr))
		case "send":
			err = runner.Send(c.Places, os.Stdout)
		case "speed":
			_, err = fmt.Printf("%.1f\n", runner.Speed())
		default:
			err = fmt.Errorf("unknown arguments: %q", args)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(1)
	}
}
