package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/local"
	"nebula/internal/maintenance"
	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
)

type serverOptions struct {
	projects                         []string
	listen, configuration, cert, key string
	capacity                         capacityFlags
	telemetry                        telemetryOptions
	noLocal                          bool
}

func (s *serverOptions) flags(f *flag.FlagSet) {
	f.Func("project", "watch a local project directory with nebula.json or nebula.ts (repeatable)", func(dir string) error {
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("expected a project directory")
		}
		s.projects = append(s.projects, dir)
		return nil
	})
	f.StringVar(&s.listen, "listen", "", "enable coordinator API, dashboard and agents on HOST:PORT")
	f.StringVar(&s.configuration, "config", "", "JSON scheduler and retention configuration")
	f.StringVar(&s.cert, "tls-cert", "", "TLS certificate for remote connections")
	f.StringVar(&s.key, "tls-key", "", "TLS key")
	f.BoolVar(&s.noLocal, "no-local-exec", false, "reserve process execution for connected agents")
	s.capacity.flags(f)
	s.telemetry.flags(f)
}

func coordinate(parent context.Context, options serverOptions, store *history.SQLite, path string, host grants, profile engine.Run, timeout time.Duration, logs io.Writer) error {
	release, err := store.Claim("")
	if err != nil {
		return err
	}
	defer release()
	cfg, err := config(options.configuration)
	if err != nil {
		return err
	}
	admin := os.Getenv("NEBULA_TOKEN")
	runner := os.Getenv("NEBULA_RUN_TOKEN")
	if runner != "" && (admin == "" || admin == runner) {
		return errors.New("NEBULA_RUN_TOKEN requires a distinct NEBULA_TOKEN")
	}
	if !cluster.Loopback(options.listen) && (admin == "" || options.cert == "" || options.key == "") {
		return errors.New("remote coordinator requires NEBULA_TOKEN, --tls-cert and --tls-key")
	}
	if (options.cert == "") != (options.key == "") {
		return errors.New("provide both TLS certificate and key")
	}
	embedded, err := options.capacity.agent("local", cfg.LocalPool, profile)
	if err != nil {
		return err
	}
	handlers := slices.DeleteFunc(slices.Clone(embedded.Handlers), func(name string) bool { return name == "readText" || name == "snapshot" })
	if options.noLocal {
		embedded.Handlers = slices.DeleteFunc(embedded.Handlers, func(name string) bool { return name == "exec" || strings.HasPrefix(name, "workspace.") })
		embedded.Container, embedded.Network, embedded.ContainerOnly = false, false, false
	} else if embedded.Container {
		if _, err := exec.LookPath(host.containerRuntime); err != nil {
			return err
		}
	}
	sch := scheduler.New(scheduler.Config{Queues: cfg.Queues, MaxReady: cfg.MaxReady, PreemptForCritical: cfg.PreemptForCritical})
	if err := sch.Register(embedded); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", options.listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	ledger, err := cluster.OpenLedger(parent, path)
	if err != nil {
		return err
	}
	defer ledger.Close()
	governor, err := local.NewGovernor(options.capacity.cgroup, embedded.Capacity.CPUMillis)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(governor.Context(parent))
	defer cancel()
	hub := cluster.NewHub(sch, ledger, store)
	ctx = hub.WithLocalUsage(ctx)
	hub.Verify = profile.Verify
	profile.Locality = cluster.InputDigest
	// Both manual replay (Definition) and automatic recovery (ResumeKey)
	// must respect the same execution boundary. A standalone process with
	// matching grants has no knowledge of the coordinator's reservations.
	domain := "cluster-v1:"
	if options.noLocal {
		domain += "remote-exec:"
	}
	profile.Definition = domain + profile.Definition
	profile.ResumeKey = domain + profile.ResumeKey
	c := &coordinator{ctx: ctx, store: store, ledger: ledger, profile: profile, scheduler: sch, hub: hub, cfg: cfg, logs: logs, timeout: timeout, artifacts: host.artifacts,
		live: map[string]*running{}, groups: map[string][]*running{}, wake: make(chan struct{}, 1)}
	c.obs = &observation{Metrics: telemetry.New(), scheduler: sch}
	if w, ok := logs.(diagnosticWriter); ok {
		c.obs.log = w.Logger
	}
	store.OnWaitingCanceled = func(id string, started, ended int64, seq int) {
		c.obs.canceledRun(id, started, ended, seq)
		if c.obs.log != nil {
			c.obs.log.Info("run canceled", "run", id)
		}
	}
	ledger.OnLaunchFailure = func(id string) {
		c.obs.Runs.LaunchFailures.Add(1)
		c.obs.completedRun(id)
	}
	api, closeInsights := startInsights(ctx, path, logs, c.obs)
	defer closeInsights()
	storage := maintenance.Service{Path: path, Artifacts: host.artifacts, Retention: cfg.Retention}
	storageAPI(api, storage)
	defer func() { cancel(); c.mu.Lock(); c.mu.Unlock(); c.wg.Wait() }()
	catalog := newCatalogAPI(c, options.projects)
	mux := catalog.routes(path, true, api)
	if err := c.obs.routes(c, mux, options.telemetry); err != nil {
		return err
	}
	c.triggerRoutes(mux)
	hooks := http.NewServeMux()
	hooks.HandleFunc("POST /hooks/{id}", c.hook)
	c.sourceRoutes(mux, hooks)
	// A separate handler set keeps runner credentials away from all existing
	// and future administrative operations, including arbitrary source upload.
	var restricted *http.ServeMux
	if runner != "" {
		restricted = catalog.routes(path, false, api)
	}
	mux.HandleFunc("GET /api/cluster", c.snapshot)
	mux.HandleFunc("POST /api/submit", c.submission)
	mux.HandleFunc("POST /api/signal", c.signal)
	mux.HandleFunc("POST /api/control", func(w http.ResponseWriter, r *http.Request) {
		var op change
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&op); err != nil {
			http.Error(w, "invalid action", 400)
			return
		}
		if err := c.change(r.Context(), op); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		json.NewEncoder(w).Encode(true)
	})
	agents := http.NewServeMux()
	if host.artifacts != "" {
		objects, err := artifact.Open(host.artifacts)
		if err != nil {
			return err
		}
		archives := cluster.Archives(objects)
		agents.HandleFunc("/api/artifacts/{digest}", func(w http.ResponseWriter, r *http.Request) {
			release, err := maintenance.AcquireStore(host.artifacts)
			if err != nil {
				http.Error(w, "artifact store unavailable", http.StatusServiceUnavailable)
				return
			}
			defer release()
			archives(w, r)
		})
	}
	check := func(expected, got string) bool {
		return expected != "" && subtle.ConstantTimeCompare([]byte(expected), []byte(got)) == 1
	}
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/hooks/") || strings.HasPrefix(r.URL.Path, "/v1/sources/") {
			hooks.ServeHTTP(w, r)
			return
		}
		key, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer {
			key = ""
		}
		if r.URL.Path == "/api/agent" || strings.HasPrefix(r.URL.Path, "/api/artifacts/") {
			name := r.Header.Get("X-Nebula-Agent")
			g := agentGrant{Pool: "general", TokenEnv: "NEBULA_AGENT_TOKEN"}
			if cfg.Agents != nil {
				g = cfg.Agents[name]
			}
			if name == "" || g.TokenEnv == "" || !check(os.Getenv(g.TokenEnv), key) {
				http.Error(w, "invalid agent credential", 401)
				return
			}
			if r.URL.Path == "/api/agent" {
				hub.ServeAgent(w, r, g.Pool, handlers)
				return
			}
			agents.ServeHTTP(w, r)
			return
		}
		target := mux
		if admin != "" {
			_, pw, _ := r.BasicAuth()
			if check(runner, key) || check(runner, pw) {
				target = restricted
			} else if !check(admin, key) && !check(admin, pw) {
				w.Header().Set("WWW-Authenticate", `Basic realm="Nebula"`)
				http.Error(w, "coordinator authentication required", 401)
				return
			}
		} else if !cluster.Loopback(r.Host) {
			http.Error(w, "expected a local host", 403)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.URL.Path != "/api/cancel" && r.Header.Get("X-Nebula-Action") != "schedule" {
			http.Error(w, "missing action header", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		target.ServeHTTP(w, r)
	})
	server := http.Server{Handler: c.obs.http(router), ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	if err := c.recover(); err != nil {
		return err
	}
	stopRetention := startRetention(ctx, storage, logs)
	defer stopRetention()
	if len(options.projects) > 0 {
		catalog.refresh()
		c.wg.Go(catalog.watch)
	}
	c.wg.Go(c.schedules)
	c.wg.Go(c.deliveries)
	result := make(chan error, 2)
	go func() { result <- c.watch() }()
	go func() {
		if options.cert != "" {
			result <- server.ServeTLS(listener, options.cert, options.key)
		} else {
			result <- server.Serve(listener)
		}
	}()
	scheme := "http"
	if options.cert != "" {
		scheme = "https"
	}
	fmt.Fprintf(logs, "Nebula coordinator: %s://%s\n", scheme, listener.Addr())
	select {
	case <-ctx.Done():
	case err = <-result:
	}
	cancel()
	server.Close()
	if parent.Err() != nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (c *coordinator) snapshot(w http.ResponseWriter, r *http.Request) {
	runID := r.URL.Query().Get("run")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	c.mu.Lock()
	live := make([]running, 0, len(c.live))
	for _, run := range c.live {
		if runID != "" && run.ID != runID {
			continue
		}
		live = append(live, *run)
	}
	c.mu.Unlock()
	slices.SortFunc(live, func(a, b running) int { return strings.Compare(a.ID, b.ID) })
	snap := c.scheduler.Inspect(runID, limit)
	result := struct {
		scheduler.Snapshot
		Runs  []running           `json:"runs"`
		Usage []cluster.LiveUsage `json:"usage,omitempty"`
	}{snap, live, c.hub.LiveUsage(runID)}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
func (c *coordinator) submission(w http.ResponseWriter, r *http.Request) {
	var b submission
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&b); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	done, err := c.launch(b.ID, b.Program, admission{fresh: true, link: r.Header.Get("traceparent")})
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if b.Detach {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]string{"id": b.ID, "status": "accepted"})
		return
	}
	select {
	case <-r.Context().Done():
		return
	case result := <-done:
		var wait *engine.WaitingError
		if errors.As(result.err, &wait) {
			json.NewEncoder(w).Encode(map[string]any{"id": b.ID, "status": "waiting", "wakeAt": wait.WakeAt})
			return
		}
		if result.err != nil {
			http.Error(w, result.err.Error(), 422)
			return
		}
		json.NewEncoder(w).Encode(result.out)
	}
}
