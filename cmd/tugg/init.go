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

// init writes down the environment that a task of this project would get: for everybody who has the project, or
// with --local for its user alone.
func (c *command) init(args []string) error {
	local := len(args) == 1 && args[0] == "--local"
	if len(args) > 0 && !local {
		return mistake("tugg init takes only --local after it; for a command of the project with this name: tugg run -- init")
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	p, err := project.Find(here)
	if err != nil {
		return err
	}
	if local {
		return c.initLocal(p)
	}
	if p.Environment.Known() {
		return fmt.Errorf("%s names an environment already, and that counts", p.File)
	}
	text, said, err := describe(p)
	if err != nil {
		return err
	}
	c.say("%s", said)
	if p.File != "" {
		c.say("Add this to %s:", p.File)
		_, err := c.out.Write(text)
		return err
	}
	return c.place(filepath.Join(p.Root, project.FileName), append([]byte(head), text...))
}

// initLocal begins with the project's own file, if there is one, because nothing of that counts beside it.
func (c *command) initLocal(p *project.Project) error {
	name, err := project.Local(p.Root)
	if err != nil {
		return err
	}
	if name == "" {
		return fmt.Errorf("a file for you alone belongs to the top directory of a Git repository, and %s is not one. The %s there counts", p.Root, project.FileName)
	}
	if exists(name) {
		return fmt.Errorf("%s exists already", name)
	}
	if p.File != "" {
		text, err := os.ReadFile(p.File)
		if err != nil {
			return err
		}
		c.say("It begins as a copy of %s, of which nothing counts any more for you.", p.File)
		return c.place(name, text)
	}
	text, said, err := describe(p)
	if err != nil {
		return fmt.Errorf("%w\n\nFor you alone, it is %s", err, name)
	}
	c.say("%s", said)
	return c.place(name, append([]byte(head), text...))
}

func describe(p *project.Project) (text []byte, said string, err error) {
	files, err := p.Files()
	if err != nil {
		return nil, "", err
	}
	text, said, err = project.Describe(p.Root, files)
	return text, said, err
}

func (c *command) place(name string, text []byte) error {
	if err := project.Write(name, text); err != nil {
		return err
	}
	c.say("It is in %s now, and counts from now on.", name)
	return nil
}
