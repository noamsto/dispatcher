package bus

import (
	"syscall"
	"unsafe"
)

// IsTerminal reports whether fd is a terminal, by the TIOCGETA ioctl rather
// than a char-device check (/dev/null is a char device).
func IsTerminal(fd uintptr) bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGETA, uintptr(unsafe.Pointer(&t)))
	return errno == 0
}

// TermWidth returns the column count of the terminal on fd, or 0 when fd is
// not a terminal or reports no width.
func TermWidth(fd uintptr) int {
	var ws struct{ Row, Col, Xpixel, Ypixel uint16 }
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return 0
	}
	return int(ws.Col)
}
