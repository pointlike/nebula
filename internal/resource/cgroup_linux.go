package resource

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func counter(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0
}

func (u *Usage) cgroup(group string, live bool) {
	if data, err := os.ReadFile(filepath.Join(group, "cpu.stat")); err == nil {
		for line := range strings.Lines(string(data)) {
			key, value, _ := strings.Cut(line, " ")
			n, ok := counter(strings.TrimSpace(value))
			if !ok {
				continue
			}
			switch key {
			case "usage_usec":
				u.CPUUs, u.CPUSource = n, CgroupV2
			case "throttled_usec":
				u.ThrottledUs, u.ThrottledSource = n, CgroupV2
			}
		}
	}
	if n, ok := memory(group, "memory.peak"); ok {
		u.PeakMemoryBytes, u.PeakMemorySource = n, CgroupV2
	}
	if live {
		if n, ok := memory(group, "memory.current"); ok {
			u.MemoryBytes, u.MemorySource = n, CgroupV2
		}
	}
	if data, err := os.ReadFile(filepath.Join(group, "io.stat")); err == nil {
		if read, written, ok := ioBytes(string(data)); ok {
			u.ReadBytes, u.WrittenBytes, u.IOSource = read, written, CgroupV2
		}
	}
}

func memory(group, file string) (int64, bool) {
	data, err := os.ReadFile(filepath.Join(group, file))
	if err != nil {
		return 0, false
	}
	return counter(strings.TrimSpace(string(data)))
}

// io.stat has one row per device, with unordered fields. An empty file
// indicates no I/O. Never replace a valid fallback with a partial sum.
func ioBytes(data string) (read, written int64, ok bool) {
	for line := range strings.Lines(data) {
		var haveRead, haveWrite bool
		for field := range strings.FieldsSeq(line) {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "rbytes":
				n, valid := counter(value)
				if !valid || haveRead || n > math.MaxInt64-read {
					return 0, 0, false
				}
				read, haveRead = read+n, true
			case "wbytes":
				n, valid := counter(value)
				if !valid || haveWrite || n > math.MaxInt64-written {
					return 0, 0, false
				}
				written, haveWrite = written+n, true
			}
		}
		if !haveRead || !haveWrite {
			return 0, 0, false
		}
	}
	return read, written, true
}
