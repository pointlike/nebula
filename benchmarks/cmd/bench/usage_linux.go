package main

import (
	"os"
	"syscall"
)

// Process totals include setup, validation and teardown, unlike ns/op.
func resources(s *sample, p *os.ProcessState) {
	u := p.SysUsage().(*syscall.Rusage)
	s.PeakKiB, s.ReadBlocks, s.WriteBlocks = int64(u.Maxrss), int64(u.Inblock), int64(u.Oublock)
}
