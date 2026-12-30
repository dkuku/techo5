package mcu

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// Linux termios constants (consistent across arm/amd64 Linux).
	tcgets = 0x5401
	tcsets = 0x5402
	tcsbrk = 0x5409
	tcflsh = 0x540B
	tcifls = 0 // TCIFLUSH

	b115200 = 0x1002
	cbaud   = 0x100F
	csize   = 0x0030
	cs8     = 0x0030
	cstopb  = 0x0040
	parenb  = 0x0100
	parodd  = 0x0200
	cread   = 0x0080
	clocal  = 0x0800
	cmspar  = 0x40000000
	crtscts = 0x80000000
	ignbrk  = 0x0001
	vmin    = 6
	vtime   = 5
)

// linuxTermios matches Linux asm-generic/termbits.h struct termios (36 bytes).
type linuxTermios struct {
	Iflag uint32
	Oflag uint32
	Cflag uint32
	Lflag uint32
	Line  uint8
	Cc    [19]uint8
}

func ioctlRetry(fd int, req uintptr, arg uintptr) error {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, arg)
		if errno == 0 {
			return nil
		}
		if errno == syscall.EINTR {
			continue
		}
		return errno
	}
}

// UART wraps the MCU serial port with mutex-serialized writes and fd-safe Close.
type UART struct {
	fd     int
	wmu    sync.Mutex
	fdmu   sync.RWMutex
	closed bool
}

// OpenUART opens path at 115200 8N1 with hardware flow control (CRTSCTS).
func OpenUART(path string) (*UART, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	var t linuxTermios
	if err := ioctlRetry(fd, tcgets, uintptr(unsafe.Pointer(&t))); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("tcgets %s: %w", path, err)
	}

	t.Iflag = ignbrk
	t.Oflag = 0
	t.Lflag = 0
	t.Line = 0
	t.Cflag &^= cbaud | csize | cstopb | parenb | parodd | cmspar
	t.Cflag |= b115200 | cs8 | cread | clocal | crtscts
	t.Cc[vmin] = 1
	t.Cc[vtime] = 0

	// Flush unread input before applying termios.
	_ = ioctlRetry(fd, tcflsh, uintptr(tcifls))

	if err := ioctlRetry(fd, tcsets, uintptr(unsafe.Pointer(&t))); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("tcsets %s: %w", path, err)
	}

	// Switch back to blocking mode for reads/writes now that CLOCAL is set.
	if err := syscall.SetNonblock(fd, false); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("clear nonblock %s: %w", path, err)
	}

	return &UART{fd: fd}, nil
}

// SendFrame encodes and writes a framed message to the MCU.
func (u *UART) SendFrame(msgType byte, payload []byte) error {
	frame, err := BuildFrame(msgType, payload)
	if err != nil {
		return err
	}
	return u.SendRaw(frame)
}

// SendRaw writes raw bytes to the MCU, handling short writes and EINTR.
func (u *UART) SendRaw(data []byte) error {
	u.wmu.Lock()
	defer u.wmu.Unlock()

	u.fdmu.RLock()
	defer u.fdmu.RUnlock()
	if u.closed {
		return errors.New("uart closed")
	}

	total := 0
	for total < len(data) {
		n, err := syscall.Write(u.fd, data[total:])
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return fmt.Errorf("uart write: %w", err)
		}
		if n <= 0 {
			return fmt.Errorf("uart write returned %d", n)
		}
		total += n
	}

	// Equivalent to tcdrain(fd).
	if err := ioctlRetry(u.fd, tcsbrk, 1); err != nil {
		return fmt.Errorf("uart drain: %w", err)
	}
	return nil
}

// Read reads bytes from the MCU, retrying on EINTR.
func (u *UART) Read(p []byte) (int, error) {
	u.fdmu.RLock()
	defer u.fdmu.RUnlock()
	if u.closed {
		return 0, errors.New("uart closed")
	}
	for {
		n, err := syscall.Read(u.fd, p)
		if err != nil && errors.Is(err, syscall.EINTR) {
			continue
		}
		return n, err
	}
}

// Close closes the underlying serial file descriptor after active I/O returns.
func (u *UART) Close() error {
	u.fdmu.Lock()
	defer u.fdmu.Unlock()
	if u.closed {
		return nil
	}
	u.closed = true
	return syscall.Close(u.fd)
}
