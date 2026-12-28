package guest

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	familyVsock = 40         // AF_VSOCK
	anybody     = 0xffffffff // VMADDR_CID_ANY
	host        = 2          // VMADDR_CID_HOST
)

// address is a sockaddr_vm (linux/vm_sockets.h).
type address struct {
	family, _ uint16
	port, cid uint32
	_         [4]byte
}

// A listener accepts connections from the Mac, which come through a kind of socket that the standard
// library does not know.
type listener struct{ fd int }

func listen(port uint32) (listener, error) {
	fd, err := syscall.Socket(familyVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return listener{}, fmt.Errorf("a socket for the Mac: %w", err)
	}
	at := address{family: familyVsock, port: port, cid: anybody}
	if _, _, errno := syscall.Syscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&at)), unsafe.Sizeof(at)); errno != 0 {
		return listener{}, fmt.Errorf("the port %d: %w", port, errno)
	}
	if err := syscall.Listen(fd, 128); err != nil {
		return listener{}, fmt.Errorf("the port %d: %w", port, err)
	}
	return listener{fd}, nil
}

// call connects to the Mac.
func call(port uint32) (*os.File, error) {
	fd, err := syscall.Socket(familyVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("a socket for the Mac: %w", err)
	}
	at := address{family: familyVsock, port: port, cid: host}
	if _, _, errno := syscall.Syscall(syscall.SYS_CONNECT, uintptr(fd), uintptr(unsafe.Pointer(&at)), unsafe.Sizeof(at)); errno != 0 {
		return nil, fmt.Errorf("calling the Mac: %w", errno)
	}
	return os.NewFile(uintptr(fd), "vsock"), nil
}

// each serves every connection on its own.
func (l listener) each(serve func(*os.File)) {
	for {
		fd, _, errno := syscall.Syscall6(syscall.SYS_ACCEPT4, uintptr(l.fd), 0, 0, syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0, 0)
		if errno == 0 {
			go serve(os.NewFile(fd, "vsock"))
		} else if !errors.Is(errno, syscall.EINTR) && !errors.Is(errno, syscall.ECONNABORTED) {
			return // the machine is being turned off
		}
	}
}
