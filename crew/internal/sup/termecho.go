package sup

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// readHidden reads one line from t, with echo off when t is a terminal file.
// Anything else (a test double, a pipe) is read as is; a terminal whose echo
// cannot be cleared is refused rather than read with the passphrase visible.
func readHidden(t io.ReadWriter) (string, error) {
	if f, ok := t.(*os.File); ok {
		fd := int(f.Fd())
		if saved, err := unix.IoctlGetTermios(fd, ioctlGetTermios); err == nil {
			quiet := *saved
			quiet.Lflag &^= unix.ECHO
			if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &quiet); err != nil {
				return "", fmt.Errorf("terminal echo: %w", err)
			}
			defer func() { _, _ = io.WriteString(t, "\n") }()
			defer func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, saved) }()
		}
	}
	line, err := bufio.NewReader(t).ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}
