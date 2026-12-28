package runner

// Confines is what the engine of a Mac tells the runner. There, the runner does what the kernel does
// for a container (docs/design/macos.md).
type Confines struct {
	Places  Places `json:"places"`
	Memory  int64  `json:"memory"` // bytes
	Network bool   `json:"network"`
}
