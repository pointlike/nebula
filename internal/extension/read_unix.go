//go:build unix

package extension

import (
	"os"
	"syscall"
)

// Don't block on a FIFO swapped in between Lstat and OpenFile.
const readFlags = os.O_RDONLY | syscall.O_NONBLOCK
