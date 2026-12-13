//go:build unix

package secrets

import (
	"os"
	"syscall"
)

// A FIFO replacing a file after Stat must not stall acquisition.
const readFlags = os.O_RDONLY | syscall.O_NONBLOCK
