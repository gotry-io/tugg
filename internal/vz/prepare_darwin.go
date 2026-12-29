//go:build arm64

package vz

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"
)

// An Installer is Apple's for one version of macOS.
type Installer struct{ Version, Build, URL string }

// Newest asks Apple for the newest macOS that can run in a machine on this Mac.
func Newest() (Installer, error) {
	return about(func(answer objc.Block) {
		class("VZMacOSRestoreImage").Send(selector("fetchLatestSupportedWithCompletionHandler:"), answer)
	})
}

func about(ask func(answer objc.Block)) (found Installer, err error) {
	image, err := restoreImage(ask)
	if err != nil {
		return found, err
	}
	defer image.Send(selector("release"))
	type version struct{ Major, Minor, Patch int }
	v := objc.Send[version](image, selector("operatingSystemVersion"))
	found.Version = fmt.Sprintf("%d.%d", v.Major, v.Minor)
	if v.Patch > 0 {
		found.Version += fmt.Sprintf(".%d", v.Patch)
	}
	found.Build = words(image.Send(selector("buildVersion")))
	found.URL = words(image.Send(selector("URL")).Send(selector("absoluteString")))
	return found, nil
}

const imageTime = 2 * time.Minute // for Apple's servers, or for reading the file

// restoreImage waits for an answer that is an installer or an error. The caller releases it.
func restoreImage(ask func(answer objc.Block)) (objc.ID, error) {
	if err := load(); err != nil {
		return 0, err
	}
	type answer struct {
		image objc.ID
		err   error
	}
	said := make(chan answer, 1)
	block := objc.NewBlock(func(_ objc.Block, image, e objc.ID) {
		said <- answer{image.Send(selector("retain")), problem(e)}
	})
	defer block.Release()
	ask(block)
	var a answer
	select {
	case a = <-said:
	case <-time.After(imageTime):
		return 0, fmt.Errorf("no answer came from Apple's framework for %v", imageTime)
	}
	if a.err == nil && a.image == 0 {
		a.err = errors.New("no installer and no reason came from Apple's framework")
	}
	return a.image, a.err
}

// Install installs macOS from an installer on this Mac into new files of a machine. It says again and again which
// part is done, from 0 to 1.
func Install(ctx context.Context, installer string, files Files, disk int64, progress func(part float64)) error {
	image, err := restoreImage(func(answer objc.Block) {
		class("VZMacOSRestoreImage").Send(selector("loadFileURL:completionHandler:"), file(installer), answer)
	})
	if err != nil {
		return fmt.Errorf("the installer cannot be read: %w", err)
	}
	defer image.Send(selector("release"))
	needs := image.Send(selector("mostFeaturefulSupportedConfiguration"))
	if needs == 0 {
		return errors.New("this macOS does not run in a machine on this Mac")
	}
	model := needs.Send(selector("hardwareModel"))
	for name, one := range map[string]objc.ID{files.Model: model, files.ID: create("VZMacMachineIdentifier")} {
		if !objc.Send[bool](one.Send(selector("dataRepresentation")), selector("writeToFile:atomically:"), text(name), true) {
			return fmt.Errorf("%s cannot be written", name)
		}
	}
	var e objc.ID
	const overwrite = 1
	if alloc("VZMacAuxiliaryStorage").Send(selector("initCreatingStorageAtURL:hardwareModel:options:error:"),
		file(files.Aux), model, overwrite, unsafe.Pointer(&e)) == 0 {
		return fmt.Errorf("making %s: %w", files.Aux, problem(e))
	}
	w, err := os.Create(files.Disk)
	if err != nil {
		return err
	}
	if err := errors.Join(w.Truncate(disk), w.Close()); err != nil {
		return err
	}
	const usual, usualMemory = 4, 4 << 30
	m, err := New(Config{
		Files: files, Throwaway: true, // it is written to the disk when all is done
		Processors: max(usual, objc.Send[int](needs, selector("minimumSupportedCPUCount"))),
		Memory:     max(usualMemory, objc.Send[int64](needs, selector("minimumSupportedMemorySize"))),
	})
	if err != nil {
		return err
	}
	var it, state objc.ID
	m.on(func() {
		it = alloc("VZMacOSInstaller").Send(selector("initWithVirtualMachine:restoreImageURL:"), m.it, file(installer))
		state = it.Send(selector("progress"))
	})
	done := make(chan error, 1)
	go func() {
		done <- m.ask(func(answer objc.Block) { it.Send(selector("installWithCompletionHandler:"), answer) })
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	defer func() { _ = m.Stop() }() // it can have turned itself off
	for {
		select {
		case err := <-done:
			return err
		case <-tick.C:
			progress(objc.Send[float64](state, selector("fractionCompleted")))
		case <-ctx.Done():
			state.Send(selector("cancel"))
			<-done
			return context.Cause(ctx)
		}
	}
}

// StartFirst is Start for a system that was just installed. It makes the first account, an administrator, and
// lets it in through SSH.
func (m *Machine) StartFirst(user, password string) error {
	who := create("VZMacGuestProvisioningOptions")
	if who == 0 {
		return errors.New("macOS on this Mac cannot make the first account of a machine. It needs macOS 27")
	}
	who.Send(selector("setFullName:"), text(user))
	who.Send(selector("setUsername:"), text(user))
	who.Send(selector("setPassword:"), text(password))
	who.Send(selector("setEnablesRemoteLogin:"), true)
	how := create("VZMacOSVirtualMachineStartOptions")
	var e objc.ID
	if !objc.Send[bool](how, selector("setGuestProvisioningOptions:error:"), who, unsafe.Pointer(&e)) {
		return fmt.Errorf("the first account: %w", problem(e))
	}
	return m.startAs(how)
}

// StartRecovery starts the system with which macOS is repaired.
func (m *Machine) StartRecovery() error {
	how := create("VZMacOSVirtualMachineStartOptions")
	how.Send(selector("setStartUpFromMacOSRecovery:"), true)
	return m.startAs(how)
}

func (m *Machine) startAs(how objc.ID) error {
	return m.ask(func(answer objc.Block) { m.it.Send(selector("startWithOptions:completionHandler:"), how, answer) })
}
