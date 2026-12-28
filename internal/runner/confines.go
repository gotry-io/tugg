package runner

// Confines is what the engine of a Mac tells the runner. There, the runner does what the kernel does
// for a container (docs/design/macos.md).
type Confines struct {
	Places  Places `json:"places"`
	Memory  string `json:"memory"` // the file that has how many bytes the step can use, which can change while it runs
	Network bool   `json:"network"`
}
