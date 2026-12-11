package resource

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWaitUsageAndPartialCgroup(t *testing.T) {
	cmd := exec.Command("sh", "-c", `echo hello > "$1"; exit 7`, "test", filepath.Join(t.TempDir(), "out"))
	if err := cmd.Run(); err == nil || cmd.ProcessState == nil {
		t.Fatalf("expected a failed process: %v", err)
	}
	state := cmd.ProcessState
	var u Usage
	u.Finish(state, "")
	r := state.SysUsage().(*syscall.Rusage)
	if u.CPUSource != Rusage || u.CPUUs != (state.UserTime()+state.SystemTime()).Microseconds() ||
		u.PeakMemorySource != Rusage || u.PeakMemoryBytes != int64(r.Maxrss)*1024 ||
		u.IOSource != Rusage || u.ReadBytes != int64(r.Inblock)*512 || u.WrittenBytes != int64(r.Oublock)*512 ||
		u.ThrottledSource != "" || u.MemorySource != "" {
		t.Fatalf("wait usage %+v for %+v", u, r)
	}

	group := t.TempDir()
	put := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(group, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("cpu.stat", "usage_usec 987\nuser_usec 123\nthrottled_usec 0\n")
	put("memory.current", "42\n")
	put("memory.peak", "unavailable\n")
	put("io.stat", "8:0 rbytes=1 wbytes=2\n8:1 rbytes=5\n")
	var partial Usage
	partial.Finish(state, group)
	if partial.CPUSource != CgroupV2 || partial.CPUUs != 987 || partial.ThrottledSource != CgroupV2 ||
		partial.PeakMemorySource != Rusage || partial.PeakMemoryBytes != u.PeakMemoryBytes ||
		partial.IOSource != Rusage || partial.WrittenBytes != u.WrittenBytes || partial.MemorySource != "" {
		t.Fatalf("partial cgroup lost fallback: %+v", partial)
	}
	data, err := json.Marshal(partial)
	var decoded Usage
	if err != nil || json.Unmarshal(data, &decoded) != nil || decoded != partial || decoded.ThrottledUs != 0 {
		t.Fatalf("measured zero did not round-trip: %s (%v)", data, err)
	}

	put("memory.peak", "512\n")
	put("io.stat", "8:0 rbytes=16 wbytes=32 rios=4\n8:1 dbytes=100 wbytes=8 rbytes=1\n")
	p := OpenProbe(os.Getpid(), group)
	defer p.Close()
	live := p.Sample()
	if live.MemorySource != CgroupV2 || live.MemoryBytes != 42 || live.PeakMemorySource != CgroupV2 ||
		live.PeakMemoryBytes != 512 || live.IOSource != CgroupV2 || live.ReadBytes != 17 || live.WrittenBytes != 40 {
		t.Fatalf("live usage: %+v", live)
	}
	put("io.stat", "")
	if u := p.Sample(); u.IOSource != CgroupV2 || u.ReadBytes != 0 || u.WrittenBytes != 0 {
		t.Fatalf("empty io.stat: %+v", u)
	}
}

func TestProcDriverSample(t *testing.T) {
	p := OpenProbe(os.Getpid(), "")
	u := p.Sample()
	p.Close()
	if u.CPUSource != ProcFS || u.PeakMemorySource != ProcFS || u.MemorySource != ProcFS ||
		u.MemoryBytes <= 0 || u.PeakMemoryBytes < u.MemoryBytes || u.ThrottledSource != "" {
		t.Fatalf("driver usage: %+v", u)
	}
	if closed := p.Sample(); closed != (Usage{}) {
		t.Fatalf("sampled a closed proc handle: %+v", closed)
	}
	if us, ok := procCPU("10 (a) b) S 0 0 0 0 0 0 0 0 0 0 10 5 1 4 0"); !ok || us != 200000 {
		t.Fatalf("stat with unusual process name: %d, %t", us, ok)
	}
}
