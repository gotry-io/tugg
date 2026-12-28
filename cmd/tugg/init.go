package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/gotry-io/tugg/internal/project"
)

const head = `# What a command of this project finds. All keys:
# https://github.com/gotry-io/tugg/blob/main/docs/design/project-file.md

`

// init writes down the environment that a task of this project would get.
func (c *command) init(args []string) error {
	if len(args) > 0 {
		return mistake("tugg init takes nothing after it; for a command of the project with this name: tugg run -- init")
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	p, err := project.Find(here)
	if err != nil {
		return err
	}
	name := filepath.Join(p.Root, project.FileName)
	if p.Environment.Known() {
		return fmt.Errorf("%s names an environment already, and that counts", name)
	}
	files, err := p.Files()
	if err != nil {
		return err
	}
	text, said, err := project.Describe(p.Root, files)
	if err != nil {
		return err
	}
	c.say("%s", said)
	if exists(name) {
		c.say("Add this to %s:", name)
		_, err := c.out.Write(text)
		return err
	}
	if err := project.Write(p.Root, append([]byte(head), text...)); err != nil {
		return err
	}
	c.say("It is in %s now, and counts from now on.", name)
	return nil
}
