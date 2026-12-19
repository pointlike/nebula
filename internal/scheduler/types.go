// Package scheduler arbitrates execution capacity across runs. It knows
// neither the contents of a command nor how a runner executes it.
package scheduler

import (
	"errors"
	"runtime"
	"slices"
	"time"

	"nebula/internal/binding"
	"nebula/internal/environment"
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
	ID            string               `json:"id"`
	OS            string               `json:"os"`
	Arch          string               `json:"arch"`
	Pool          string               `json:"pool"`
	Labels        []string             `json:"labels"`
	Handlers      []string             `json:"handlers"`
	Capacity      Resources            `json:"capacity"`
	Reserved      Resources            `json:"reserved"`
	MaxConcurrent int                  `json:"maxConcurrent"`
	Container     bool                 `json:"container,omitempty"`
	Network       bool                 `json:"network,omitempty"`
	ContainerOnly bool                 `json:"containerOnly,omitempty"`
	Bindings      []binding.Capability `json:"bindings,omitempty"`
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
	TimeoutMs          int64             `json:"timeoutMs,omitempty"`
	QueueTimeoutMs     int64             `json:"queueTimeoutMs,omitempty"`
	Resources          Resources         `json:"resources"`
	Requires           Requirements      `json:"requires"`
	Concurrency        Concurrency       `json:"concurrency"`
	Preemption         string            `json:"preemption,omitempty"`
	PreferredCPUMillis int64             `json:"preferredCPUMillis,omitempty"`
	Environment        *environment.Spec `json:"environment,omitempty"`
	Bindings           []binding.Request `json:"bindings,omitempty"`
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

// QueueDeadline uses the original ready timestamp even after a lost
// offer or restart. A zero value means there is no queue limit.
func (o *Options) QueueDeadline(queuedAt int64) int64 {
	if o == nil || o.QueueTimeoutMs == 0 {
		return 0
	}
	return queuedAt + o.QueueTimeoutMs*1000
}

func (o *Options) Validate() error {
	if o.TimeoutMs < 0 || o.TimeoutMs > 36500*24*60*60*1000 {
		return errors.New("invalid step timeout")
	}
	if o.QueueTimeoutMs < 0 || o.QueueTimeoutMs > 36500*24*60*60*1000 {
		return errors.New("invalid queue timeout")
	}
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
	if env := o.Environment; env != nil {
		if err := env.Validate(); err != nil {
			return err
		}
		if p := env.Pin; p != nil && (o.Requires.OS != "" && o.Requires.OS != p.OS ||
			o.Requires.Arch != "" && o.Requires.Arch != p.Arch) {
			return errors.New("environment platform conflicts with scheduling requirements")
		}
	}
	return binding.Validate(o.Bindings)
}

// SupportsEnvironment identifies handlers governed by execution grants.
func SupportsEnvironment(handler string) bool {
	return handler == "exec" || handler == "workspace.exec" || handler == "workspace.snapshot"
}

// ValidateFor checks a physical attempt. Unlike an authored request, it
// must carry a complete pin before it can enter the queue or reach an agent.
func (o *Options) ValidateFor(handler string) error {
	if len(o.Bindings) != 0 && !binding.Supports(handler) {
		return errors.New("handler does not support bindings")
	}
	if env := o.Environment; env != nil {
		if !SupportsEnvironment(handler) {
			return errors.New("handler does not support execution environments")
		}
		if env.Pin == nil {
			return env.CheckPin()
		}
	}
	return o.Validate()
}

func (o *Options) Equal(other Options) bool {
	return o.TimeoutMs == other.TimeoutMs && o.QueueTimeoutMs == other.QueueTimeoutMs && o.samePlacement(&other)
}

// Deadlines are replay invariants, but do not change where a ready
// request can run. Different budgets can share a single placement check.
func (o *Options) samePlacement(other *Options) bool {
	x, y := o.Requires, other.Requires
	a, b := o.Environment, other.Environment
	return o.Resources == other.Resources && o.PreferredCPUMillis == other.PreferredCPUMillis &&
		o.Concurrency == other.Concurrency && o.Preemption == other.Preemption &&
		slices.Equal(o.Bindings, other.Bindings) &&
		(a == b || a != nil && b != nil && a.Equal(*b)) &&
		x.OS == y.OS && x.Arch == y.Arch && x.Pool == y.Pool && slices.Equal(x.Labels, y.Labels)
}

func (o Options) Clone() Options {
	o.Requires.Labels = slices.Clone(o.Requires.Labels)
	o.Bindings = slices.Clone(o.Bindings)
	if o.Environment != nil {
		env := *o.Environment
		if env.Pin != nil {
			pin := *env.Pin
			env.Pin = &pin
		}
		o.Environment = &env
	}
	return o
}

func (a Agent) clone() Agent {
	a.Labels = slices.Clone(a.Labels)
	a.Handlers = slices.Clone(a.Handlers)
	a.Bindings = slices.Clone(a.Bindings)
	return a
}

// Normalize validates the advertisement and fills the capacity defaults
// used for both live registration and durable inventory.
func (a *Agent) Normalize() error {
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
	return binding.ValidateCapabilities(a.Bindings)
}

// Fits checks static feasibility. Zero memory/disk capacity means an
// unmetered dimension. CPU always has a finite budget.
func (a Agent) Fits(handler string, options Options) bool {
	return a.Normalize() == nil && options.ValidateFor(handler) == nil && a.FitsValidated(handler, &options)
}

// FitsValidated avoids rescanning a registered agent's entire binding catalog
// for every local attempt. The caller must Normalize the agent and ValidateFor
// the handler before using this path.
func (a *Agent) FitsValidated(handler string, options *Options) bool {
	return a.mismatch(handler, options) == "" && a.Capacity.fits(Resources{}, options.Resources.request())
}

var (
	errContainerOnly = errors.New("a container environment is required for execution")
	errContainer     = errors.New("container execution not granted")
	errNetwork       = errors.New("container network access not granted")
)

// CheckGrants checks permissions for an already validated request. Apply it
// independently to the run and its agent: placement cannot expand grants.
func (a *Agent) CheckGrants(handler string, env *environment.Spec) error {
	if env == nil {
		if a.ContainerOnly && SupportsEnvironment(handler) {
			return errContainerOnly
		}
		return nil
	}
	p := env.Pin
	if p == nil || p.Executor != "host" && p.Executor != "container" {
		return env.CheckPin()
	}
	if p.Executor == "host" {
		if a.ContainerOnly {
			return errContainerOnly
		}
		return nil
	}
	if !a.Container {
		return errContainer
	}
	if p.Network == "bridge" && !a.Network {
		return errNetwork
	}
	return nil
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
