//go:build !linux

package resource

type Probe struct{}

func OpenProbe(int, string) *Probe { return &Probe{} }
func (*Probe) Close()              {}
func (*Probe) Sample() Usage       { return Usage{} }
func (*Usage) cgroup(string, bool) {}
