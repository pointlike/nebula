//go:build unix

package history

import (
	"os"
	"syscall"

	"nebula/internal/engine"
)

func claim(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, engine.ErrConflict
		}
		return nil, err
	}
	// A previous owner may have unlinked the file between open and flock.
	// Only the inode still reachable by its name can grant ownership.
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		f.Close()
		return nil, engine.ErrConflict
	}
	return func() {
		if current, err := os.Lstat(path); err == nil && current.Size() == 0 && os.SameFile(info, current) {
			os.Remove(path)
		}
		f.Close()
	}, nil
}
