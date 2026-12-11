package resource

import (
	"os"
	"strconv"
	"strings"
)

// Probe is for periodic agent sampling only. Pin the proc directory before
// Wait can reap the process; a reused PID must never expose another task.
type Probe struct {
	group string
	proc  *os.Root
}

func OpenProbe(pid int, group string) *Probe {
	proc, _ := os.OpenRoot("/proc/" + strconv.Itoa(pid))
	return &Probe{group: group, proc: proc}
}

func (p *Probe) Close() {
	if p.proc != nil {
		p.proc.Close()
	}
}

// Sample falls back to the driver process for counters that the cgroup
// doesn't expose. procfs does not include still-running children.
func (p *Probe) Sample() Usage {
	var u Usage
	if p.group != "" {
		u.cgroup(p.group, true)
	}
	if p.proc == nil {
		return u
	}
	if u.CPUSource == "" {
		if data, err := p.proc.ReadFile("stat"); err == nil {
			if us, ok := procCPU(string(data)); ok {
				u.CPUUs, u.CPUSource = us, ProcFS
			}
		}
	}
	if u.MemorySource == "" || u.PeakMemorySource == "" {
		if data, err := p.proc.ReadFile("status"); err == nil {
			for line := range strings.Lines(string(data)) {
				key, value, _ := strings.Cut(line, ":")
				if key != "VmHWM" && key != "VmRSS" {
					continue
				}
				n, ok := counter(strings.TrimSuffix(strings.TrimSpace(value), " kB"))
				if !ok {
					continue
				}
				if key == "VmRSS" && u.MemorySource == "" {
					u.MemoryBytes, u.MemorySource = n*1024, ProcFS
				}
				if key == "VmHWM" && u.PeakMemorySource == "" {
					u.PeakMemoryBytes, u.PeakMemorySource = n*1024, ProcFS
				}
			}
		}
	}
	if u.IOSource == "" {
		if data, err := p.proc.ReadFile("io"); err == nil {
			var read, written int64
			var haveRead, haveWrite bool
			for line := range strings.Lines(string(data)) {
				key, value, _ := strings.Cut(line, ":")
				switch key {
				case "read_bytes":
					read, haveRead = counter(strings.TrimSpace(value))
				case "write_bytes":
					written, haveWrite = counter(strings.TrimSpace(value))
				}
			}
			if haveRead && haveWrite {
				u.ReadBytes, u.WrittenBytes, u.IOSource = read, written, ProcFS
			}
		}
	}
	return u
}

func procCPU(stat string) (int64, bool) {
	// Field 2 (comm) can itself contain spaces and closing parentheses.
	end := strings.LastIndexByte(stat, ')')
	if end == -1 {
		return 0, false
	}
	var ticks int64
	field := 3
	for value := range strings.FieldsSeq(stat[end+1:]) {
		// 14..17: user, kernel and waited-for children, in Linux USER_HZ.
		if field >= 14 {
			n, ok := counter(value)
			if !ok {
				return 0, false
			}
			ticks += n
			if field == 17 {
				return ticks * 10_000, true
			}
		}
		field++
	}
	return 0, false
}
