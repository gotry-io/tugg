package runner

// Confines is what the engine of a Mac tells the runner. There, the runner does what the kernel does
// for a container (docs/design/macos.md).
type Confines struct {
	Places  Places `json:"places"`
	Memory  string `json:"memory,omitempty"` // the file that has how many bytes the step can use, which can change while it runs
	Network bool   `json:"network"`
	Alone   *Alone `json:"alone,omitempty"` // instead of the sandbox, if the step has the Mac for itself
}

// An Alone is a Mac that a step has for itself, as the Mac on which it runs describes it to the runner inside
// (docs/design/macos-machines.md).
type Alone struct {
	User   string   `json:"user"` // the account of the command
	Env    []string `json:"env"`  // all variables that the command finds
	Memory int64    `json:"memory"`
	Free   int64    `json:"free"` // bytes on the disk of the Mac when the step begins
}

// NetworkAlone is what is known of the network of a step that has a Mac for itself. The Mac under it notes
// that before the step starts, because the machine can disappear.
func NetworkAlone(open bool) Network {
	if !open {
		return Network{}
	}
	return Network{Unwatched: "macOS itself uses the network all the time, so nobody can tell what the step has sent"}
}
