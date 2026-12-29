//go:build arm64

package vz

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego/objc"
)

// Entitlements are those that the signature of the program needs, as codesign reads them.
const Entitlements = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>com.apple.security.virtualization</key><true/></dict></plist>
`

// Files are those of a machine in its directory.
type Files struct {
	Disk  string // the system and everything on it
	Aux   string // what its firmware remembers
	Model string // which kind of Mac it is
	ID    string // which one it is, which macOS on the disk expects
}

// In are the files of a system in a directory. The model and the identity are those of all systems that come
// from one installation, so they can be somewhere else.
func In(dir, common string) Files {
	return Files{filepath.Join(dir, "disk"), filepath.Join(dir, "aux"), filepath.Join(common, "model"), filepath.Join(common, "id")}
}

// A Share is a directory of this Mac that the machine can mount under its tag, and only read.
type Share struct{ Tag, Dir string }

// A Config is what a machine has.
type Config struct {
	Files
	Processors int
	Memory     int64
	Disks      []string // further ones
	// Sticks are the same, but the machine takes them for USB sticks. What macOS formats on a built-in disk is
	// encrypted for the machine that does it, and no copy of that machine can read it later. On a stick it is not,
	// and then every machine can read it, also as a built-in disk.
	Sticks    []string
	Shares    []Share
	Card      *os.File // the other end of its network card, a socket of datagrams
	Address   string   // of the card
	Throwaway bool     // nothing on its disks has to outlive a power cut
}

// The machine reads and writes its disks through the memory that this Mac has for files. Without that, a start
// takes two seconds longer.
const (
	cached     = 2 // VZDiskImageCachingModeCached
	flushed    = 2 // VZDiskImageSynchronizationModeFsync
	neverFlush = 3 // VZDiskImageSynchronizationModeNone
)

// A Machine is one that can run once.
type Machine struct {
	queue uintptr
	it    objc.ID
	ended chan error // gets what ended it, or nil when it turned itself off
}

// watcher is the class whose objects are told that a machine has ended.
var watcher = sync.OnceValues(func() (objc.Class, error) {
	return objc.RegisterClass("TuggMachineWatcher", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{Cmd: selector("guestDidStopVirtualMachine:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID) { tell(self, nil) }},
		{Cmd: selector("virtualMachine:didStopWithError:"), Fn: func(self objc.ID, _ objc.SEL, _, e objc.ID) { tell(self, problem(e)) }},
	})
})

// watched are the machines by the objects that are told of their end.
var watched sync.Map

func tell(watch objc.ID, why error) {
	if ended, ok := watched.LoadAndDelete(watch); ok {
		ended.(chan error) <- why
	}
}

// New prepares a machine. It does not start it.
func New(c Config) (*Machine, error) {
	if err := load(); err != nil {
		return nil, err
	}
	all, err := c.build()
	if err != nil {
		return nil, err
	}
	return machine(all)
}

func machine(config objc.ID) (*Machine, error) {
	var e objc.ID
	if !objc.Send[bool](config, selector("validateWithError:"), unsafe.Pointer(&e)) {
		return nil, fmt.Errorf("the virtual machine cannot be like this: %w", problem(e))
	}
	kind, err := watcher()
	if err != nil {
		return nil, err
	}
	m := &Machine{queue: newQueue("tugg.machine", 0), ended: make(chan error, 1)}
	m.it = alloc("VZVirtualMachine").Send(selector("initWithConfiguration:queue:"), config, m.queue)
	if m.it == 0 {
		return nil, errors.New("this macOS makes no virtual machine")
	}
	watch := objc.ID(kind).Send(selector("alloc")).Send(selector("init"))
	watched.Store(watch, m.ended)
	m.on(func() { m.it.Send(selector("setDelegate:"), watch) })
	return m, nil
}

// build turns a configuration into that of the framework.
func (c Config) build() (objc.ID, error) {
	var e objc.ID
	platform := create("VZMacPlatformConfiguration")
	model := contents(c.Model)
	identity := contents(c.ID)
	if model == 0 || identity == 0 {
		return 0, fmt.Errorf("the virtual machine lacks %s or %s", c.Model, c.ID)
	}
	platform.Send(selector("setHardwareModel:"), alloc("VZMacHardwareModel").Send(selector("initWithDataRepresentation:"), model))
	platform.Send(selector("setMachineIdentifier:"), alloc("VZMacMachineIdentifier").Send(selector("initWithDataRepresentation:"), identity))
	platform.Send(selector("setAuxiliaryStorage:"), alloc("VZMacAuxiliaryStorage").Send(selector("initWithURL:"), file(c.Aux)))

	all := create("VZVirtualMachineConfiguration")
	all.Send(selector("setPlatform:"), platform)
	all.Send(selector("setBootLoader:"), create("VZMacOSBootLoader"))
	all.Send(selector("setCPUCount:"), uint(c.Processors))
	all.Send(selector("setMemorySize:"), uint64(c.Memory))

	flush := flushed
	if c.Throwaway {
		flush = neverFlush
	}
	var disks []objc.ID
	for i, name := range slices.Concat([]string{c.Disk}, c.Disks, c.Sticks) {
		from := alloc("VZDiskImageStorageDeviceAttachment").Send(selector("initWithURL:readOnly:cachingMode:synchronizationMode:error:"),
			file(name), false, cached, flush, unsafe.Pointer(&e))
		if from == 0 {
			return 0, fmt.Errorf("the disk %s of the virtual machine: %w", name, problem(e))
		}
		kind := "VZVirtioBlockDeviceConfiguration"
		if i > len(c.Disks) {
			kind = "VZUSBMassStorageDeviceConfiguration"
		}
		disks = append(disks, alloc(kind).Send(selector("initWithAttachment:"), from))
	}
	all.Send(selector("setStorageDevices:"), list(disks...))

	var shares []objc.ID
	for _, one := range c.Shares {
		dir := alloc("VZSharedDirectory").Send(selector("initWithURL:readOnly:"), file(one.Dir), true)
		share := alloc("VZVirtioFileSystemDeviceConfiguration").Send(selector("initWithTag:"), text(one.Tag))
		share.Send(selector("setShare:"), alloc("VZSingleDirectoryShare").Send(selector("initWithDirectory:"), dir))
		shares = append(shares, share)
	}
	all.Send(selector("setDirectorySharingDevices:"), list(shares...))

	if c.Card != nil {
		card := create("VZVirtioNetworkDeviceConfiguration")
		handle := alloc("NSFileHandle").Send(selector("initWithFileDescriptor:closeOnDealloc:"), int(c.Card.Fd()), false)
		card.Send(selector("setAttachment:"), alloc("VZFileHandleNetworkDeviceAttachment").Send(selector("initWithFileHandle:"), handle))
		card.Send(selector("setMACAddress:"), alloc("VZMACAddress").Send(selector("initWithString:"), text(c.Address)))
		all.Send(selector("setNetworkDevices:"), list(card))
	}

	// The recovery system shows nothing without a screen, and takes keys only from a keyboard.
	screen := alloc("VZMacGraphicsDisplayConfiguration").Send(selector("initWithWidthInPixels:heightInPixels:pixelsPerInch:"), 1280, 800, 80)
	graphics := create("VZMacGraphicsDeviceConfiguration")
	graphics.Send(selector("setDisplays:"), list(screen))
	all.Send(selector("setGraphicsDevices:"), list(graphics))
	all.Send(selector("setKeyboards:"), list(create("VZUSBKeyboardConfiguration")))
	all.Send(selector("setPointingDevices:"), list(create("VZUSBScreenCoordinatePointingDeviceConfiguration")))
	all.Send(selector("setEntropyDevices:"), list(create("VZVirtioEntropyDeviceConfiguration")))
	return all, nil
}

// on does something on the machine's queue, and returns when it is done.
func (m *Machine) on(do func()) {
	done := make(chan struct{})
	block := objc.NewBlock(func(objc.Block) { do(); close(done) })
	defer block.Release()
	async(m.queue, block)
	<-done
}

// ask has the machine do something that it answers later, on its queue. The answer is an error or nothing.
func (m *Machine) ask(send func(answer objc.Block)) error {
	said := make(chan error, 1)
	answer := objc.NewBlock(func(_ objc.Block, e objc.ID) { said <- problem(e) })
	defer answer.Release()
	m.on(func() { send(answer) })
	return <-said
}

// Start returns when the machine runs, or says why it does not.
func (m *Machine) Start() error {
	return m.ask(func(answer objc.Block) { m.it.Send(selector("startWithCompletionHandler:"), answer) })
}

// Ended gets what has ended the machine: nil when it turned itself off, or the reason. After Stop, it gets
// nothing.
func (m *Machine) Ended() <-chan error { return m.ended }

// Stop ends the machine at once, as if its power was cut.
func (m *Machine) Stop() error {
	return m.ask(func(answer objc.Block) { m.it.Send(selector("stopWithCompletionHandler:"), answer) })
}
