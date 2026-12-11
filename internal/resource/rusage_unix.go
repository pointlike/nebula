//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package resource

import (
	"os"
	"runtime"
	"syscall"
)

func (u *Usage) rusage(state *os.ProcessState) {
	r, _ := state.SysUsage().(*syscall.Rusage)
	if r == nil {
		return
	}
	// Darwin reports bytes; Linux and the BSDs report KiB.
	if r.Maxrss >= 0 {
		u.PeakMemoryBytes, u.PeakMemorySource = int64(r.Maxrss), Rusage
		if runtime.GOOS != "darwin" {
			u.PeakMemoryBytes *= 1024
		}
	}
	// Linux derives these fields from storage bytes in 512-byte units.
	// Other systems may report operation counts, which aren't byte counts.
	if runtime.GOOS == "linux" && r.Inblock >= 0 && r.Oublock >= 0 {
		u.ReadBytes, u.WrittenBytes = int64(r.Inblock)*512, int64(r.Oublock)*512
		u.IOSource = Rusage
	}
}
