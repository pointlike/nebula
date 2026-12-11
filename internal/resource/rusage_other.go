//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package resource

import "os"

func (*Usage) rusage(*os.ProcessState) {}
