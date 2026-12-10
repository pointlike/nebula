// Package scheduler arbitrates execution capacity across runs. It knows
// neither the contents of a command nor how a runner executes it.
package scheduler

import (
	"errors"
	"runtime"
	"slices"
	"time"
)

type Config struct {
	// Override the clock to simulate the same policy with virtual time.
	Now                func() time.Time `json:"-"`
	PreemptForCritical bool             `json:"preemptForCritical"`
	Queues             map[string]Queue `json:"queues"`
	MaxReady           int              `json:"maxReady"`
}

type Queue struct {
	Weight            int `json:"weight"`
	MaxConcurrentRuns int `json:"maxConcurrentRuns"`
}

type Agent struct {
	ID            string    `json:"id"`
	OS            string    `json:"os"`
	Arch          string    `json:"arch"`
	Pool          string    `json:"pool"`
	Labels        []string  `json:"labels"`
	Handlers      []string  `json:"handlers"`
	Capacity      Resources `json:"capacity"`
	Reserved      Resources `json:"reserved"`
	MaxConcurrent int       `json:"maxConcurrent"`
}

type Resources struct {
	CPUMillis int64 `json:"cpuMillis"`
	Memory    int64 `json:"memory"`
	Disk      int64 `json:"disk"`
}

type Policy struct {
	Queue    string `json:"queue"`
	Priority string `json:"priority"`
}

type Options struct {
	Resources          Resources    `json:"resources"`
	Requires           Requirements `json:"requires"`
	Concurrency        Concurrency  `json:"concurrency"`
	Preemption         string       `json:"preemption,omitempty"`
	PreferredCPUMillis int64        `json:"preferredCPUMillis,omitempty"`
}

type Requirements struct {
	OS     string   `json:"os,omitempty"`
	Arch   string   `json:"arch,omitempty"`
	Pool   string   `json:"pool,omitempty"`
	Labels []string `json:"labels,omitempty"`
}

type Concurrency struct {
	Group string `json:"group,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

func (o Options) Validate() error {
	if !o.Resources.valid() || o.PreferredCPUMillis < 0 {
		return errors.New("resource requests must be nonnegative")
	}
	if o.PreferredCPUMillis > 0 && o.PreferredCPUMillis < o.Resources.request().CPUMillis {
		return errors.New("preferred CPU is below minimum")
	}
	if o.Preemption != "" && o.Preemption != "never" && o.Preemption != "restart" {
		return errors.New("invalid preemption policy")
	}
	c := o.Concurrency
	if c.Limit < 0 || (c.Group != "") != (c.Limit > 0) {
		return errors.New("concurrency requires a group and a positive limit")
	}
	return nil
}

func (o Options) Equal(other Options) bool {
	x, y := o.Requires, other.Requires
	return o.Resources == other.Resources && o.PreferredCPUMillis == other.PreferredCPUMillis &&
		o.Concurrency == other.Concurrency && o.Preemption == other.Preemption &&
		x.OS == y.OS && x.Arch == y.Arch && x.Pool == y.Pool && slices.Equal(x.Labels, y.Labels)
}

func (o Options) clone() Options {
	o.Requires.Labels = slices.Clone(o.Requires.Labels)
	return o
}

func (a Agent) clone() Agent {
	a.Labels = slices.Clone(a.Labels)
	a.Handlers = slices.Clone(a.Handlers)
	return a
}

func (a *Agent) defaults() error {
	if a.ID == "" || !a.Capacity.valid() || a.MaxConcurrent < 0 {
		return errors.New("invalid agent ID, capacity or concurrency")
	}
	if a.Capacity.CPUMillis == 0 {
		cpus := a.MaxConcurrent
		if cpus == 0 {
			cpus = runtime.GOMAXPROCS(0)
		}
		a.Capacity.CPUMillis = int64(cpus) * 1000
		if a.Capacity.CPUMillis <= 0 || a.Capacity.CPUMillis/1000 != int64(cpus) {
			return errors.New("invalid agent concurrency")
		}
	}
	if !a.Reserved.valid() || a.Reserved.CPUMillis > a.Capacity.CPUMillis || a.Reserved.Memory > a.Capacity.Memory || a.Reserved.Disk > a.Capacity.Disk {
		return errors.New("invalid critical reserve")
	}
	return nil
}

// Fits checks static feasibility. Zero memory/disk capacity means an
// unmetered dimension. CPU always has a finite budget.
func (a Agent) Fits(handler string, options Options) bool {
	return a.defaults() == nil && options.Validate() == nil &&
		a.matches(handler, options.Requires) && a.Capacity.fits(Resources{}, options.Resources.request())
}

func (a Agent) matches(handler string, req Requirements) bool {
	if (req.OS != "" && a.OS != req.OS) || (req.Arch != "" && a.Arch != req.Arch) ||
		(req.Pool != "" && a.Pool != req.Pool) ||
		(!slices.Contains(a.Handlers, handler) && !slices.Contains(a.Handlers, "*")) {
		return false
	}
	for _, label := range req.Labels {
		if !slices.Contains(a.Labels, label) {
			return false
		}
	}
	return true
}

func (r Resources) valid() bool {
	return r.CPUMillis >= 0 && r.Memory >= 0 && r.Disk >= 0
}

func (r Resources) request() Resources {
	if r.CPUMillis == 0 {
		r.CPUMillis = 1000
	}
	return r
}

func (r Resources) fits(used, need Resources) bool {
	const unlimited = 1<<63 - 1
	memory, disk := r.Memory, r.Disk
	if memory == 0 {
		memory = unlimited
	}
	if disk == 0 {
		disk = unlimited
	}
	return need.CPUMillis <= r.CPUMillis-used.CPUMillis &&
		need.Memory <= memory-used.Memory && need.Disk <= disk-used.Disk
}

func (r *Resources) add(n Resources, sign int64) {
	r.CPUMillis += sign * n.CPUMillis
	r.Memory += sign * n.Memory
	r.Disk += sign * n.Disk
}
