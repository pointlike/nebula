package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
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
	"nebula/internal/maintenance"
	"nebula/internal/oidclogin"
	"nebula/internal/project"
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
		Container: run.Container, Network: run.Network, ContainerOnly: run.ContainerOnly, Bindings: run.Bindings,
		Reserved: scheduler.Resources{CPUMillis: int64(reserve)},
		Capacity: scheduler.Resources{CPUMillis: int64(cpu), Memory: a.memory << 20, Disk: a.disk << 20}}, nil
}

type agentGrant struct {
	Pool     string `json:"pool"`
	TokenEnv string `json:"tokenEnv"`
	Disabled bool   `json:"disabled,omitempty"`
}
type serverConfig struct {
	OIDC                  *oidclogin.Config          `json:"oidc"`
	AuditRetentionDays    int                        `json:"auditRetentionDays"`
	Retention             maintenance.Settings       `json:"retention"`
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
	cfg := serverConfig{MaxRuns: 128, MaxReady: 100000, LocalPool: "general", DeliveryRetentionDays: 30, AuditRetentionDays: 90,
		MaxPendingEvents: 10_000, MaxPendingBytes: 64 << 20}
	if err := readConfig(path, &cfg); err != nil {
		return cfg, err
	}
	if cfg.MaxRuns < 1 || cfg.MaxReady < 1 {
		return cfg, errors.New("maxRuns and maxReady must be positive")
	}
	if cfg.DeliveryRetentionDays < 1 || cfg.DeliveryRetentionDays > 3650 {
		return cfg, errors.New("deliveryRetentionDays must be 1–3650")
	}
	if cfg.AuditRetentionDays < 1 || cfg.AuditRetentionDays > 3650 {
		return cfg, errors.New("auditRetentionDays must be 1–3650")
	}
	if cfg.MaxPendingEvents < 1 || cfg.MaxPendingBytes < 1 {
		return cfg, errors.New("maxPendingEvents and maxPendingBytes must be positive")
	}
	for name, q := range cfg.Queues {
		if q.Weight < 1 || q.MaxConcurrentRuns < 0 || name == "" {
			return cfg, fmt.Errorf("invalid queue %q", name)
		}
	}
	keys := map[string]bool{"": true, os.Getenv("NEBULA_TOKEN"): true, os.Getenv("NEBULA_RUN_TOKEN"): true}
	if cfg.Agents == nil && os.Getenv("NEBULA_AGENT_TOKEN") != "" && keys[os.Getenv("NEBULA_AGENT_TOKEN")] {
		return cfg, errors.New("agent credential must be distinct")
	}
	if !project.ValidID(cfg.LocalPool) {
		return cfg, errors.New("invalid local pool")
	}
	for id, g := range cfg.Agents {
		if !project.ValidID(id) || !project.ValidID(g.Pool) || id == "local" {
			return cfg, fmt.Errorf("invalid agent name or pool for %q", id)
		}
		if g.Disabled {
			continue
		}
		if g.TokenEnv == "" || keys[os.Getenv(g.TokenEnv)] {
			return cfg, fmt.Errorf("invalid pool or missing agent credentials for %q", id)
		}
		keys[os.Getenv(g.TokenEnv)] = true
	}
	return cfg, nil
}

func agentCommand(ctx context.Context, args []string, logs io.Writer) error {
	f := flag.NewFlagSet("agent", flag.ContinueOnError)
	f.SetOutput(logs)
	addr := f.String("connect", "", "coordinator URL")
	cert := f.String("tls-cert", "", "client certificate for the coordinator")
	keyFile := f.String("tls-key", "", "client private key")
	defaultName, _ := os.Hostname()
	name := f.String("name", defaultName, "unique agent identity")
	dir := f.String("dir", ".nebula-agent", "private agent state and object directory")
	var host grants
	host.processFlags(f)
	host.extensions.flag(f)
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
	if err := host.extensions.load(io.Discard, false); err != nil {
		return err
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	store, err := artifact.Open(abs)
	if err != nil {
		return err
	}
	if err := maintenance.RegisterStore(ctx, "", abs, false); err != nil {
		return err
	}
	var run engine.Run
	host.artifacts, host.noCache = abs, true
	if err := host.configureRun(&run, io.Discard, ""); err != nil {
		return err
	}
	if run.Container {
		if _, err := exec.LookPath(host.containerRuntime); err != nil {
			return err
		}
	}
	info, err := cap.agent(*name, "", run)
	if err != nil {
		return err
	}
	a := cluster.Agent{Server: endpoint, Key: key, Dir: abs, Info: info, Steps: run.Steps, Workspace: run.Scopes["workspace"], Store: store, Logs: &lockedWriter{out: logs}}
	a.Extensions = host.extensions.descriptors
	if *cert != "" || *keyFile != "" {
		if *cert == "" || *keyFile == "" || !strings.HasPrefix(endpoint, "https://") {
			return errors.New("agent mTLS requires HTTPS and both --tls-cert and --tls-key")
		}
		pair, err := tls.LoadX509KeyPair(*cert, *keyFile)
		if err != nil {
			return err
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
		defer transport.CloseIdleConnections()
		a.Client = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	governor, err := local.NewGovernor(cap.cgroup, info.Capacity.CPUMillis)
	if err != nil {
		return err
	}
	return a.Run(governor.Context(ctx))
}
