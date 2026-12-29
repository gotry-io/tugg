//go:build arm64

package vz

import (
	"errors"
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// What the framework needs of the system's library: a queue on which everything about a machine happens.
var (
	newQueue func(label string, attributes uintptr) uintptr
	async    func(queue uintptr, do objc.Block)
)

// load opens the frameworks once.
var load = sync.OnceValue(func() error {
	for _, one := range []string{
		"/System/Library/Frameworks/Foundation.framework/Foundation",
		"/System/Library/Frameworks/Virtualization.framework/Virtualization",
	} {
		if _, err := purego.Dlopen(one, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
			return err
		}
	}
	system, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW)
	if err != nil {
		return err
	}
	purego.RegisterLibFunc(&newQueue, system, "dispatch_queue_create")
	purego.RegisterLibFunc(&async, system, "dispatch_async")
	return nil
})

func selector(name string) objc.SEL { return objc.RegisterName(name) }

// class is a class of the framework. One that this version of macOS does not have gives objects that are nil,
// and what is asked of them does nothing.
func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func alloc(name string) objc.ID { return class(name).Send(selector("alloc")) }

// create makes an object without any arguments.
func create(name string) objc.ID { return alloc(name).Send(selector("init")) }

func text(s string) objc.ID {
	return class("NSString").Send(selector("stringWithUTF8String:"), s)
}

func file(path string) objc.ID { return class("NSURL").Send(selector("fileURLWithPath:"), text(path)) }

func contents(path string) objc.ID {
	return class("NSData").Send(selector("dataWithContentsOfFile:"), text(path))
}

func list(all ...objc.ID) objc.ID {
	array := class("NSMutableArray").Send(selector("array"))
	for _, one := range all {
		array.Send(selector("addObject:"), one)
	}
	return array
}

func words(s objc.ID) string {
	if s == 0 {
		return ""
	}
	return objc.Send[string](s, selector("UTF8String"))
}

// ErrLimit says that macOS starts no further machine beside those that run. Apple's license allows two.
var ErrLimit = errors.New("macOS runs no more than two virtual machines with macOS at once")

const limitExceeded = 6 // VZErrorVirtualMachineLimitExceeded

// problem is an error of the framework's in the words of the system.
func problem(e objc.ID) error {
	if e == 0 {
		return nil
	}
	domain, code := words(e.Send(selector("domain"))), objc.Send[int](e, selector("code"))
	if domain == "VZErrorDomain" && code == limitExceeded {
		return ErrLimit
	}
	err := fmt.Errorf("%s (%s %d)", words(e.Send(selector("localizedDescription"))), domain, code)
	if why := e.Send(selector("localizedFailureReason")); why != 0 {
		err = fmt.Errorf("%w: %s", err, words(why))
	}
	return err
}
