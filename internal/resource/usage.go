// Package resource describes best-effort attempt measurements. It is independent
// of the executor, scheduler and workflow protocol.
package resource

import (
	"encoding/json"
	"os"
)

const (
	Rusage   = "rusage"
	CgroupV2 = "cgroupv2"
	ProcFS   = "procfs"
)

// Usage holds cumulative counters and wall durations in microseconds. A nonempty
// source means the corresponding counter was measured, even when zero (omitted
// from JSON). IO covers both read and written bytes. MemoryBytes is live only.
type Usage struct {
	CPUUs            int64  `json:"cpuUs,omitempty"`
	CPUSource        string `json:"cpuSource,omitempty"`
	PeakMemoryBytes  int64  `json:"peakMemoryBytes,omitempty"`
	PeakMemorySource string `json:"peakMemorySource,omitempty"`
	MemoryBytes      int64  `json:"memoryBytes,omitempty"`
	MemorySource     string `json:"memorySource,omitempty"`
	ReadBytes        int64  `json:"readBytes,omitempty"`
	WrittenBytes     int64  `json:"writtenBytes,omitempty"`
	IOSource         string `json:"ioSource,omitempty"`
	ThrottledUs      int64  `json:"throttledUs,omitempty"`
	ThrottledSource  string `json:"throttledSource,omitempty"`
	SetupUs          int64  `json:"setupUs,omitempty"`
	ProcessUs        int64  `json:"processUs,omitempty"`
	CleanupUs        int64  `json:"cleanupUs,omitempty"`
	ArtifactUs       int64  `json:"artifactUs,omitempty"`
}

// Measurements accompany both remote outcomes and journal results. A bad
// optional counter must never invalidate a completion or block recovery.
func (u *Usage) UnmarshalJSON(data []byte) error {
	type wire Usage
	var v wire
	if json.Unmarshal(data, &v) != nil || !Usage(v).Valid() {
		*u = Usage{}
		return nil
	}
	*u = Usage(v)
	return nil
}

func (u Usage) Valid() bool {
	if u == (Usage{}) {
		return false
	}
	for _, s := range [...]string{u.CPUSource, u.MemorySource, u.PeakMemorySource, u.IOSource, u.ThrottledSource} {
		switch s {
		case "", CgroupV2, ProcFS, Rusage:
		default:
			return false
		}
	}
	return min(u.CPUUs, u.MemoryBytes, u.PeakMemoryBytes, u.ReadBytes, u.WrittenBytes, u.ThrottledUs,
		u.SetupUs, u.ProcessUs, u.CleanupUs, u.ArtifactUs) >= 0
}

// Finish uses the state returned by Wait, never process-wide RUSAGE_CHILDREN
// (which would mix concurrent attempts). A delegated group, if any, includes
// the whole process tree and overrides only the counters it provides.
func (u *Usage) Finish(state *os.ProcessState, group string) {
	if state != nil && state.SysUsage() != nil {
		u.CPUUs = (state.UserTime() + state.SystemTime()).Microseconds()
		u.CPUSource = Rusage
		u.rusage(state)
	}
	if group != "" {
		u.cgroup(group, false)
	}
}
