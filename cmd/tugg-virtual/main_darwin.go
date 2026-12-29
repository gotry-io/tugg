//go:build arm64

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/gotry-io/tugg/internal/engine/mac/machine"
	"github.com/gotry-io/tugg/internal/engine/mac/site"
	"github.com/gotry-io/tugg/internal/virtual/mac"
)

func main() {
	if err := do(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tugg:", err)
		os.Exit(1)
	}
}

func do(args []string) error {
	unknown := fmt.Errorf("unknown arguments: %q", args)
	if len(args) == 0 {
		return unknown
	}
	if args[0] == site.Word && len(args) == 3 {
		return machine.Serve(args[1], args[2], os.Stdin, os.Stdout)
	}
	place, err := mac.Own()
	if err != nil {
		return err
	}
	switch what := args[0]; {
	case what == "missing" && len(args) == 2:
		fmt.Println(strings.Join(place.Missing(args[1]), " "))
		return nil
	case what == "fetch" && len(args) == 1:
		return place.Fetch()
	case what == "put" && len(args) == 2:
		return place.Put(args[1], os.Stdin)
	case what == "running" && len(args) == 1:
		all, err := place.Running()
		for n, turn := range all {
			fmt.Println(n, turn)
		}
		return err
	case what == "sizes" && len(args) == 1:
		all, err := place.Sizes()
		for n, size := range all {
			fmt.Println(n, size)
		}
		return err
	case what == "remove" && len(args) == 1:
		return place.Remove()
	case len(args) < 2:
		return unknown
	}
	n, err := strconv.Atoi(args[1])
	if err != nil {
		return unknown
	}
	one := place.Machine(n)
	switch {
	case args[0] == "use" && len(args) == 2:
		bytes, err := one.Use()
		fmt.Println(bytes)
		return err
	case args[0] == "delete" && len(args) == 2:
		return one.Delete()
	case args[0] == "end" && len(args) == 3:
		return one.End(args[2])
	case args[0] == "dial" && len(args) == 2:
		return one.Dial(os.Stdin, os.Stdout)
	case (args[0] == "start" || args[0] == "run") && len(args) == 6:
		processors, err := strconv.Atoi(args[4])
		if err != nil {
			return unknown
		}
		megabytes, err := strconv.ParseInt(args[5], 10, 64)
		if err != nil {
			return unknown
		}
		if args[0] == "run" {
			return one.Run(args[2], args[3], mac.Size{Processors: processors, Megabytes: megabytes})
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		gone := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin) // it ends with whoever has asked, on whatever computer that is
			close(gone)
		}()
		err = one.Start(args[2], args[3], func() *exec.Cmd { return exec.Command(self, append([]string{"run"}, args[1:]...)...) }, gone)
		if errors.Is(err, mac.ErrMissing) {
			fmt.Println("missing")
			return nil
		}
		return err
	}
	return unknown
}
