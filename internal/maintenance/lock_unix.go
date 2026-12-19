//go:build unix

package maintenance

import (
	"errors"
	"os"
	"syscall"
)

func syncStoreDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// No lock file to remove, replace or copy into a backup. A sweep yields to
// existing users, including exporters, backups and anonymous executions.
func lockStore(dir string, lock storeLockMode) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	switch lock {
	case trySharedStore:
		mode = syscall.LOCK_SH | syscall.LOCK_NB
	case exclusiveStore:
		mode = syscall.LOCK_EX | syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), mode); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errStoreBusy
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
