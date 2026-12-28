package main

import (
	"context"
	"net"
	"os/exec"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/coordinator"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/engine/docker"
	"github.com/gotry-io/tugg/internal/ledger"
	"github.com/gotry-io/tugg/internal/load"
	"github.com/gotry-io/tugg/internal/login"
	"github.com/gotry-io/tugg/internal/payload"
	"github.com/gotry-io/tugg/internal/ssh"
	"github.com/gotry-io/tugg/internal/virtual"
)

// A hypervisor is a machine that can perhaps start virtual ones, and the connection to it.
type hypervisor struct {
	*virtual.Host
	installation string
	through      func(script string) (net.Conn, error)
	on           func(engine.Engine) coordinator.Machine // which is as busy as the machine that it is on
	close        func()
}

func (h hypervisor) Start(ctx context.Context, number int, turn string, processors int, memory int64) (coordinator.Machine, error) {
	if err := h.Host.Start(ctx, number, turn, processors, memory); err != nil {
		return nil, err
	}
	e, err := docker.NewWhole(h.installation, func(context.Context) (net.Conn, error) { return h.through(h.Dial(number)) }, login.Find)
	if err != nil {
		return nil, err
	}
	return h.on(e), nil
}

func (h hypervisor) Close() error {
	h.close()
	return nil
}

// connectVirtual connects to a machine for its virtual ones. It is a connection of its own for each of them,
// because an SSH server allows only so many uses of one.
func connectVirtual(ctx context.Context, installation, dir string, w ledger.Worker) (coordinator.Virtual, error) {
	program, err := payload.Virtual()
	if err != nil {
		return nil, err
	}
	guest, err := payload.Runner("linux", "arm64")
	if err != nil {
		return nil, err
	}
	h := hypervisor{installation: installation}
	if w.Address == api.Local {
		h.Host = virtual.New(installation, func(ctx context.Context, script string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", script)
		}, program, guest)
		h.through = func(script string) (net.Conn, error) { return ssh.Through("sh", "-c", script) }
		h.on, h.close = func(e engine.Engine) coordinator.Machine { return near{e} }, func() {}
		return h, nil
	}
	link, err := ssh.Connect(ctx, w.Address, ssh.Route{}, load.Script, dir)
	if err != nil {
		return nil, err
	}
	h.Host, h.through = virtual.New(installation, link.Command, program, guest), link.Through
	h.on, h.close = func(e engine.Engine) coordinator.Machine { return far{e, link} }, link.Close
	return h, nil
}
