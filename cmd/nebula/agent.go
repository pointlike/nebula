package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"nebula/internal/artifact"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/local"
	"nebula/internal/scheduler"
)

type capacityFlags struct {
	reserve      float64
	cgroup       string
	cpu          float64
	memory, disk int64
	jobs         int
	labels       string
}

func (a *capacityFlags) flags(f *flag.FlagSet) {
	f.Float64Var(&a.reserve, "reserve-cpu", 0, "cores reserved for critical work")
	f.StringVar(&a.cgroup, "cgroup-root", "", "delegated Linux cgroup v2 directory for process quotas")
	f.Float64Var(&a.cpu, "cpu", float64(runtime.GOMAXPROCS(0)), "CPU capacity in cores")
	f.Int64Var(&a.memory, "memory-mib", 0, "memory capacity in MiB (0 = unbounded)")
	f.Int64Var(&a.disk, "disk-mib", 0, "workspace capacity in MiB (0 = unbounded)")
	f.IntVar(&a.jobs, "slots", 0, "maximum concurrent attempts")
	f.StringVar(&a.labels, "labels", "", "comma-separated placement labels")
}

func (a capacityFlags) agent(id, pool string, run engine.Run) (scheduler.Agent, error) {
	if id == "" || !(a.cpu >= 0.001 && a.cpu <= 1e6) || !(a.reserve >= 0 && a.reserve <= a.cpu) || a.memory < 0 || a.memory >= 1<<42 || a.disk < 0 || a.disk >= 1<<42 || a.jobs < 0 {
		return scheduler.Agent{}, errors.New("invalid agent name or capacity")
	}
	cpu, reserve := math.Round(a.cpu*1000), math.Round(a.reserve*1000)
	if cpu/1000 != a.cpu || reserve/1000 != a.reserve {
		return scheduler.Agent{}, errors.New("CPU capacity and reserve must be whole millicores")
	}
	handlers := slices.Sorted(maps.Keys(run.Steps))
	if run.Scopes["workspace"] != nil {
		handlers = append(handlers, "workspace.exec", "workspace.snapshot")
	}
	var labels []string
	for _, label := range strings.Split(a.labels, ",") {
		if label = strings.TrimSpace(label); label != "" {
			labels = append(labels, label)
		}
	}
	return scheduler.Agent{ID: id, OS: runtime.GOOS, Arch: runtime.GOARCH, Pool: pool, Labels: labels, Handlers: handlers, MaxConcurrent: a.jobs,
		Container: run.Container, Network: run.Network, ContainerOnly: run.ContainerOnly,
		Reserved: scheduler.Resources{CPUMillis: int64(reserve)},
		Capacity: scheduler.Resources{CPUMillis: int64(cpu), Memory: a.memory << 20, Disk: a.disk << 20}}, nil
}

type agentGrant struct {
	Pool     string `json:"pool"`
	TokenEnv string `json:"tokenEnv"`
}
type serverConfig struct {
	PreemptForCritical    bool                       `json:"preemptForCritical"`
	Queues                map[string]scheduler.Queue `json:"queues"`
	Agents                map[string]agentGrant      `json:"agents"`
	MaxReady              int                        `json:"maxReady"`
	MaxRuns               int                        `json:"maxRuns"`
	DeliveryRetentionDays int                        `json:"deliveryRetentionDays"`
	MaxPendingEvents      int                        `json:"maxPendingEvents"`
	MaxPendingBytes       int64                      `json:"maxPendingBytes"`
	LocalPool             string                     `json:"localPool"`
}

func config(path string) (serverConfig, error) {
	cfg := serverConfig{MaxRuns: 128, MaxReady: 100000, LocalPool: "general", DeliveryRetentionDays: 30,
		MaxPendingEvents: 10_000, MaxPendingBytes: 64 << 20}
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return cfg, err
		}
		defer f.Close()
		decoder := json.NewDecoder(f)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return cfg, err
		}
	}
	if cfg.MaxRuns < 1 || cfg.MaxReady < 1 {
		return cfg, errors.New("maxRuns and maxReady must be positive")
	}
	if cfg.DeliveryRetentionDays < 1 || cfg.DeliveryRetentionDays > 3650 {
		return cfg, errors.New("deliveryRetentionDays must be 1–3650")
	}
	if cfg.MaxPendingEvents < 1 || cfg.MaxPendingBytes < 1 {
		return cfg, errors.New("maxPendingEvents and maxPendingBytes must be positive")
	}
	for name, q := range cfg.Queues {
		if q.Weight < 1 || q.MaxConcurrentRuns < 0 || name == "" {
			return cfg, fmt.Errorf("invalid queue %q", name)
		}
	}
	for id, g := range cfg.Agents {
		if g.Pool == "" || g.TokenEnv == "" || os.Getenv(g.TokenEnv) == "" || id == "local" {
			return cfg, fmt.Errorf("invalid pool or missing agent credentials for %q", id)
		}
	}
	return cfg, nil
}

func agentCommand(ctx context.Context, args []string, logs io.Writer) error {
	f := flag.NewFlagSet("agent", flag.ContinueOnError)
	f.SetOutput(logs)
	addr := f.String("connect", "", "coordinator URL")
	defaultName, _ := os.Hostname()
	name := f.String("name", defaultName, "unique agent identity")
	dir := f.String("dir", ".nebula-agent", "private agent state and object directory")
	var build buildOptions
	build.processFlags(f)
	var cap capacityFlags
	cap.flags(f)
	if err := f.Parse(args); err != nil {
		return err
	}
	endpoint, err := cluster.Endpoint(*addr)
	if err != nil {
		return err
	}
	key := os.Getenv("NEBULA_AGENT_TOKEN")
	if key == "" || f.NArg() != 0 || *name == "local" {
		return errors.New("agent requires NEBULA_AGENT_TOKEN, --connect URL and a non-local name")
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	store, err := artifact.Open(abs)
	if err != nil {
		return err
	}
	var run engine.Run
	build.artifacts, build.noCache = abs, true
	if err := (grants{buildOptions: build}).configureRun(&run, io.Discard, ""); err != nil {
		return err
	}
	if run.Container {
		if _, err := exec.LookPath(build.containerRuntime); err != nil {
			return err
		}
	}
	info, err := cap.agent(*name, "", run)
	if err != nil {
		return err
	}
	a := cluster.Agent{Server: endpoint, Key: key, Dir: abs, Info: info, Steps: run.Steps, Workspace: run.Scopes["workspace"], Store: store, Logs: &lockedWriter{out: logs}}
	governor, err := local.NewGovernor(cap.cgroup, info.Capacity.CPUMillis)
	if err != nil {
		return err
	}
	return a.Run(governor.Context(ctx))
}
