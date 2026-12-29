package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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

	"nebula/internal/access"
	"nebula/internal/artifact"
	"nebula/internal/cluster"
	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/local"
	"nebula/internal/maintenance"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
)

type serverOptions struct {
	projects                         []string
	listen, configuration, cert, key string
	capacity                         capacityFlags
	telemetry                        telemetryOptions
	noLocal                          bool
	recordSimulation                 bool
	grace                            time.Duration
	postgres                         bool
	replica, s3Config, agentCA       string
	tls                              *tls.Config
	term                             *leaderTerm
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
	f.DurationVar(&s.grace, "shutdown-grace", 5*time.Second, "time for active coordinator turns to finish on shutdown")
	f.StringVar(&s.configuration, "config", "", "JSON scheduler and retention configuration")
	f.StringVar(&s.cert, "tls-cert", "", "TLS certificate for remote connections")
	f.StringVar(&s.key, "tls-key", "", "TLS key")
	f.StringVar(&s.agentCA, "agent-ca", "", "CA bundle for required agent client certificates")
	f.BoolVar(&s.postgres, "postgres", false, "participate in leader election using NEBULA_POSTGRES_URL")
	f.StringVar(&s.replica, "replica", "", "unique coordinator name for --postgres")
	f.StringVar(&s.s3Config, "s3-config", "", "JSON object storage settings; use --artifacts as local cache")
	f.BoolVar(&s.noLocal, "no-local-exec", false, "reserve process execution for connected agents")
	f.BoolVar(&s.recordSimulation, "record-simulation", false, "record fleet changes and run admission metadata for historical simulations")
	s.capacity.flags(f)
	s.telemetry.flags(f)
}

func (s *serverOptions) validate() error {
	if err := s.telemetry.validate(s.listen); err != nil {
		return err
	}
	if s.recordSimulation && s.listen == "" {
		return errors.New("--record-simulation requires --listen or --project")
	}
	if s.grace < 0 {
		return errors.New("--shutdown-grace must be non-negative")
	}
	if s.listen == "" && s.agentCA == "" {
		return nil
	}
	admin, runner := os.Getenv("NEBULA_TOKEN"), os.Getenv("NEBULA_RUN_TOKEN")
	if runner != "" && (admin == "" || admin == runner) {
		return errors.New("NEBULA_RUN_TOKEN requires a distinct NEBULA_TOKEN")
	}
	if !cluster.Loopback(s.listen) && (admin == "" || s.cert == "" || s.key == "") {
		return errors.New("remote coordinator requires NEBULA_TOKEN, --tls-cert and --tls-key")
	}
	if (s.cert == "") != (s.key == "") {
		return errors.New("provide both TLS certificate and key")
	}
	if s.cert != "" {
		pair, err := tls.LoadX509KeyPair(s.cert, s.key)
		if err != nil {
			return err
		}
		// Serve and diagnose the same certificate, even after file rotation.
		s.tls = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	}
	if s.agentCA != "" {
		if s.listen == "" || s.cert == "" {
			return errors.New("--agent-ca requires --listen and server TLS")
		}
		pem, err := os.ReadFile(s.agentCA)
		if err != nil {
			return err
		}
		cas := x509.NewCertPool()
		if !cas.AppendCertsFromPEM(pem) {
			return errors.New("no certificates in --agent-ca")
		}
		// Browser and CLI traffic shares this listener. Only agent paths
		// require a verified client chain in addition to the bearer token.
		s.tls.ClientAuth, s.tls.ClientCAs = tls.VerifyClientCertIfGiven, cas
	}
	return nil
}

func coordinate(parent context.Context, options serverOptions, store *history.Store, path string, host grants, profile engine.Run, timeout time.Duration, logs io.Writer) error {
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
	if options.postgres && cfg.Agents == nil {
		return errors.New("PostgreSQL replicas require named agent credentials")
	}
	embedded, err := options.capacity.agent("local", cfg.LocalPool, profile)
	if err != nil {
		return err
	}
	handlers := slices.DeleteFunc(slices.Clone(embedded.Handlers), func(name string) bool { return name == "readText" || name == "snapshot" })
	if options.noLocal {
		embedded.Bindings = nil
		embedded.Handlers = slices.DeleteFunc(embedded.Handlers, func(name string) bool {
			return name == "exec" || strings.HasPrefix(name, "workspace.") || host.extensions.handlers[name] != nil
		})
		embedded.Container, embedded.Network, embedded.ContainerOnly = false, false, false
	} else if embedded.Container {
		if _, err := exec.LookPath(host.containerRuntime); err != nil {
			return err
		}
	}
	// Load queues from the durable snapshot before recovery. Starting from
	// the bootstrap file here would resurrect file-only queues on failover.
	sch := scheduler.New(scheduler.Config{})
	if err := sch.Register(embedded); err != nil {
		return err
	}
	var listener net.Listener
	if options.term == nil {
		listener, err = net.Listen("tcp", options.listen)
		if err != nil {
			return err
		}
		defer listener.Close()
	}
	ledger, err := cluster.OpenLedger(parent, path)
	if err != nil {
		return err
	}
	defer ledger.Close()
	if admin == "" {
		p := ledger.Access.Policy()
		if cfg.OIDC != nil || !p.LocalAuth() && (!p.NeedsSetup() || len(p.Teams)+len(p.Grants)+len(p.Boundaries) != 0) {
			return errors.New("managed coordinator requires NEBULA_TOKEN")
		}
	}
	governor, err := local.NewGovernor(options.capacity.cgroup, embedded.Capacity.CPUMillis)
	if err != nil {
		return err
	}
	// Interrupt startup immediately. Once serving, keep this context alive
	// through the drain so accepted work can commit and agents can reply.
	ctx, cancel := context.WithCancelCause(governor.Context(context.WithoutCancel(parent)))
	defer cancel(engine.ErrShutdown)
	stopStartup := context.AfterFunc(parent, func() { cancel(engine.ErrShutdown) })
	defer stopStartup()
	hub := cluster.NewHub(sch, ledger, store)
	hub.Extensions = host.extensions.descriptors
	hub.Bindings = profile.Bindings
	if options.term != nil {
		hub.Epoch, hub.Authority = options.term.lease.Epoch, options.term.valid
	}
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
	c := &coordinator{tokenAuth: admin != "", ctx: ctx, store: store, ledger: ledger, profile: profile, scheduler: sch, hub: hub, cfg: cfg, logs: logs, timeout: timeout, artifacts: host.artifacts, term: options.term, objects: host.objects,
		live: map[string]*running{}, groups: map[string][]*running{}, wake: make(chan struct{}, 1)}
	c.bindings = host.extensions.catalog
	if options.tls != nil && options.tls.Certificates[0].Leaf != nil {
		c.certExpires = options.tls.Certificates[0].Leaf.NotAfter.UnixMicro()
	}
	if host.artifacts != "" && c.objects == nil {
		c.objects, err = artifact.Open(host.artifacts)
		if err != nil {
			return err
		}
	}
	c.obs = &observation{Metrics: telemetry.New(), scheduler: sch, remote: host.remote != nil, infrastructure: c.counters}
	if w, ok := logs.(diagnosticWriter); ok {
		c.obs.log = w.Logger
	}
	store.OnWaitingCanceled = func(id string, started, ended int64, seq int) {
		c.obs.canceledRun(id, started, ended, seq)
		// No active execution will run finish for this committed cancellation.
		if err := ledger.Forget(ctx, id); err != nil && ctx.Err() == nil {
			fmt.Fprintf(logs, "forget canceled run %q: %v\n", id, err)
		}
		c.notifyWake()
		// A parent's terminal commit can cancel children under c.mu.
		// Only the root has an attached client to notify here.
		if !engine.IsChildID(id) {
			c.mu.Lock()
			c.respondLocked(id, reply{err: engine.ErrCanceled})
			c.mu.Unlock()
		}
		if c.obs.log != nil {
			c.obs.log.Info("run canceled", "run", id)
		}
	}
	ledger.OnLaunchFailure = func(id string) {
		c.obs.Runs.LaunchFailures.Add(1)
		c.obs.completedRun(id)
	}
	// Validate the deployment's identity provider before committing a seed.
	passwords := make(passwordLimit, 2)
	login, err := c.loginRoutes(admin, passwords)
	if err != nil {
		return err
	}
	if err := c.openManagement(ctx); err != nil {
		return fmt.Errorf("coordinator configuration: %w", err)
	}
	// Restore holds before sampling the initial fleet or publishing work.
	if err := hub.RestoreHolds(ctx); err != nil {
		if parent.Err() != nil {
			return nil
		}
		return err
	}
	if options.recordSimulation {
		c.obs.simulation = newSimulationRecorder(c.obs, c.schedulerConfig())
	}
	api, closeInsights := startInsights(ctx, path, logs, c.obs)
	defer closeInsights()
	storage := maintenance.Service{Path: path, Artifacts: host.artifacts, Retention: c.currentRetention()}
	if api != nil {
		api.Storage = c.storageReports(storage)
		c.forecasts = api.Forecast.Profiles
		api.Forecast.Hints = c.forecastHints
	}
	defer func() { cancel(engine.ErrShutdown); c.mu.Lock(); c.mu.Unlock(); c.wg.Wait() }()
	catalog := newCatalogAPI(c, options.projects)
	displayDB := path
	if options.postgres {
		displayDB = "PostgreSQL"
	}
	mux := catalog.routes(displayDB, true, api)
	c.managementRoutes(mux)
	c.agentAdminRoutes(mux)
	c.configurationRoutes(mux)
	if err := c.obs.routes(c, mux, options.telemetry); err != nil {
		return err
	}
	c.triggerRoutes(mux)
	c.automationRoutes(mux)
	hooks := http.NewServeMux()
	hooks.HandleFunc("POST /hooks/{id}", c.hook)
	c.sourceRoutes(mux, hooks)
	// Instance-wide endpoints opt in to the scoped API, never the reverse.
	restricted := catalog.routes(displayDB, false, api)
	assets := dashboard.Assets()
	c.accessRoutes(mux, true, passwords)
	c.accessRoutes(restricted, false, passwords)
	mux.HandleFunc("GET /api/cluster", c.snapshot)
	mux.HandleFunc("GET /api/doctor", c.doctor)
	mux.HandleFunc("GET /api/extensions", c.listExtensions)
	mux.HandleFunc("POST /api/extensions/plan", c.planExtension)
	mux.HandleFunc("GET /api/bindings", c.listBindings)
	mux.HandleFunc("POST /api/bindings/plan", c.planBinding)
	mux.HandleFunc("GET /api/fleet", c.fleetView)
	mux.HandleFunc("POST /api/fleet", c.fleetAction)
	mux.HandleFunc("POST /api/fleet/plan", c.fleetPlan)
	mux.HandleFunc("POST /api/fleet/rollout", c.rollout)
	restricted.HandleFunc("GET /api/cluster", c.explain)
	mux.HandleFunc("POST /api/submit", c.submission)
	mux.HandleFunc("POST /api/rerun", catalog.rerun)
	for _, m := range []*http.ServeMux{mux, restricted} {
		m.HandleFunc("POST /api/signal", c.signal)
		m.HandleFunc("POST /api/control", c.control)
	}
	agents := http.NewServeMux()
	if c.objects != nil {
		archives := hub.Archives(c.objects)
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
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/hooks/") || strings.HasPrefix(r.URL.Path, "/v1/sources/") {
			hooks.ServeHTTP(w, r)
			return
		}
		key, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer {
			key = ""
		}
		if r.URL.Path == "/api/agent" || r.URL.Path == "/api/agent/enroll" || strings.HasPrefix(r.URL.Path, "/api/artifacts/") {
			if options.agentCA != "" && (r.TLS == nil || len(r.TLS.VerifiedChains) == 0) {
				http.Error(w, "agent certificate required", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/api/agent/enroll" && r.Method == http.MethodPost {
				c.redeemEnrollment(w, r)
				return
			}
			name := r.Header.Get("X-Nebula-Agent")
			pool, ok := c.authenticateWorker(name, key, strings.HasPrefix(r.URL.Path, "/api/artifacts/"))
			if !ok {
				http.Error(w, "invalid agent credential", 401)
				return
			}
			if r.URL.Path == "/api/agent" {
				// HTTP shutdown doesn't wait for upgraded connections.
				// Join them before closing the ledger used for receipts.
				c.mu.Lock()
				if ctx.Err() != nil {
					c.mu.Unlock()
					http.Error(w, "coordinator stopping", http.StatusServiceUnavailable)
					return
				}
				c.wg.Add(1)
				c.mu.Unlock()
				defer c.wg.Done()
				hub.ServeAgent(w, r, pool, handlers)
				return
			}
			agents.ServeHTTP(w, r)
			return
		}
		if admin == "" && !cluster.Loopback(r.Host) {
			http.Error(w, "expected a local host", 403)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.URL.Path != "/api/cancel" && r.Header.Get("X-Nebula-Action") != "schedule" {
			http.Error(w, "missing action header", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == "GET" && (r.URL.Path == "/" || r.URL.Path == "/index.html" || r.URL.Path == "/nebula.svg" || strings.HasPrefix(r.URL.Path, "/assets/")) {
			assets.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/auth/setup" || r.URL.Path == "/auth/login" || strings.HasPrefix(r.URL.Path, "/auth/oidc/") {
			login.ServeHTTP(w, r)
			return
		}
		u, err := c.authenticate(r, admin, runner, key)
		if err != nil {
			catalogResponse(w, 401, map[string]bool{"oidc": cfg.OIDC != nil, "setup": ledger.Access.Policy().NeedsSetup()}, nil)
			return
		}
		target := restricted
		if u.Admin() {
			target = mux
		}
		c.serveAs(w, r, u, target)
	})
	server := http.Server{Handler: c.obs.http(router), TLSConfig: options.tls, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	if err := c.recover(); err != nil {
		if parent.Err() != nil {
			return nil
		}
		return err
	}
	if !stopStartup() {
		return nil
	}
	stopRetention := c.startManagedRetention(ctx, storage, logs)
	defer stopRetention()
	if len(options.projects) > 0 {
		catalog.refresh()
		c.wg.Go(catalog.watch)
	}
	c.wg.Go(c.schedules)
	c.wg.Go(c.deliveries)
	result := make(chan error, 2)
	c.wg.Go(func() { result <- c.watch() })
	if options.term != nil {
		err := options.term.serve(parent, c, server.Handler, result, options.grace)
		cancel(engine.ErrShutdown)
		return err
	}
	go func() {
		if options.cert != "" {
			result <- server.ServeTLS(listener, "", "")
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
	case <-parent.Done():
		c.drain(options.grace)
	case err = <-result:
	}
	cancel(engine.ErrShutdown)
	// Let in-flight HTTP handlers leave the stores before closing them.
	closing, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if server.Shutdown(closing) != nil {
		server.Close()
	}
	if parent.Err() != nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (c *coordinator) control(w http.ResponseWriter, r *http.Request) {
	var op change
	if err := decodeBody(w, r, 8192, &op); err != nil {
		http.Error(w, "invalid action", 400)
		return
	}
	u := principal(r)
	if err := c.controlAs(r.Context(), u, op); errors.Is(err, access.ErrDenied) {
		http.Error(w, "access denied", 403)
		return
	} else if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	c.audit(u.Name, op.Action, op.ID, "ok")
	catalogResponse(w, 200, true, nil)
}

func (c *coordinator) controlAs(ctx context.Context, u access.Principal, op change) error {
	allowed := u.Admin()
	switch op.Action {
	case "drain", "undrain":
		// Enrollment can turn an unknown shared worker into a named one.
		// Fence both that transition and grant/membership changes until
		// the hold commits. Fleet actions do not acquire c.mu themselves.
		c.mu.Lock()
		defer c.mu.Unlock()
		_, release := c.ledger.Access.Fence()
		defer release()
		allowed = u.Agent(u.Name, "manage", op.ID, c.agentPool(op.ID))
	case "cancel":
		allowed = c.canRunAction(ctx, u, op.ID, "operate")
	}
	if !allowed || !u.Valid() {
		return access.ErrDenied
	}
	return c.change(ctx, op)
}

func (c *coordinator) snapshot(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	view := query.Get("view")
	limit, _ := strconv.Atoi(query.Get("limit"))
	var runID string
	var page scheduler.QueuePage
	switch view {
	case "": // CLI: optionally inspect only one run, with full placement maps.
		runID = query.Get("run")
	case "queues":
		page.Queue, page.Limit = query.Get("queue"), limit
		page.Offset, _ = strconv.Atoi(query.Get("offset"))
		page.SelectedRun = query.Get("selectedRun")
		page.Invocation, _ = strconv.Atoi(query.Get("invocation"))
		page.Attempt, _ = strconv.Atoi(query.Get("attempt"))
	case "agents": // Inventory and all leases, without any ready tickets.
	default:
		http.Error(w, "unknown cluster view", http.StatusBadRequest)
		return
	}
	type liveRun struct {
		running
		runs.Execution
		Pipeline string `json:"pipeline,omitempty"`
	}
	c.mu.Lock()
	live := make([]liveRun, 0, len(c.live))
	ids := make([]string, 0, len(c.live))
	for _, run := range c.live {
		if runID != "" && run.ID != runID {
			continue
		}
		row := liveRun{running: *run}
		if view != "" {
			row.Pipeline = run.who.Scope
		}
		live = append(live, row)
		ids = append(ids, run.ID)
	}
	c.mu.Unlock()
	phases := c.execution(ids)
	for i := range live {
		live[i].Execution = phases[live[i].ID]
	}
	slices.SortFunc(live, func(a, b liveRun) int { return strings.Compare(a.ID, b.ID) })
	result := struct {
		scheduler.Snapshot
		Runs           []liveRun           `json:"runs"`
		Usage          []cluster.LiveUsage `json:"usage,omitempty"`
		Infrastructure infrastructure      `json:"infrastructure,omitzero"`
		History        []queueSample       `json:"history,omitzero"`
		Capacity       *forecast.Capacity  `json:"capacity,omitempty"`
	}{Runs: live}
	if view == "" {
		result.Snapshot = c.scheduler.Inspect(runID, limit)
	} else {
		result.Snapshot, result.Capacity = c.clusterView(r.Context(), view, page)
	}
	result.Usage = c.hub.LiveUsage(runID)
	if view != "queues" {
		result.Infrastructure = c.infrastructure(r.Context())
	} else if page.Queue != "" {
		result.History = c.obs.queues.recent(page.Queue, result.At)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func launchError(w http.ResponseWriter, err error) {
	if errors.Is(err, engine.ErrShutdown) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, errCapacity) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	http.Error(w, err.Error(), http.StatusConflict)
}

func (c *coordinator) submission(w http.ResponseWriter, r *http.Request) {
	var b submission
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&b); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	a := admission{caller: principal(r), fresh: true, attach: !b.Detach, link: r.Header.Get("traceparent")}
	query := r.URL.Query()
	if query.Get("timeout") == "inherit" {
		b.Program.Timeout = 0
	}
	done, err := c.launchSubmission(r.Context(), b, a, query.Get("selectors") == "captured")
	if errors.Is(err, access.ErrDenied) {
		http.Error(w, "access denied", 403)
		return
	}
	if err != nil {
		launchError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if b.Detach {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]string{"id": b.ID, "status": "accepted"})
		return
	}
	var result reply
	select {
	case result = <-done:
	case <-r.Context().Done():
		c.mu.Lock()
		delete(c.attached, b.ID)
		c.mu.Unlock()
		// Both channels may already be ready when the handler runs.
		select {
		case result = <-done:
		default:
			result.err = r.Context().Err()
		}
	}
	outcome := executionResult(b.ID, result.out, result.err)
	if outcome.Error != nil && c.ctx.Err() != nil && (errors.Is(result.err, context.Canceled) || errors.Is(result.err, engine.ErrShutdown)) {
		http.Error(w, "run accepted; inspect its status after restart", http.StatusServiceUnavailable)
		return
	}
	if b.Envelope {
		w.Header().Set(resultHeader, "v1")
		if outcome.Error != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
		}
		json.NewEncoder(w).Encode(outcome)
		return
	}
	if wait := outcome.WaitingError; wait != nil {
		json.NewEncoder(w).Encode(map[string]any{"id": b.ID, "status": "waiting", "wakeAt": wait.WakeAt, "reason": wait.Reason})
		return
	}
	if result.err != nil {
		http.Error(w, result.err.Error(), http.StatusUnprocessableEntity)
		return
	}
	json.NewEncoder(w).Encode(result.out)
}
