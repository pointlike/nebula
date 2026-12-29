package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
	"nebula/internal/telemetry/export/otlp"
	"nebula/internal/telemetry/export/prometheus"
)

type telemetryOptions struct {
	metrics, jsonLogs bool
	application       bool
	propagate         bool
	endpoint          string
	interval          time.Duration
}

func (o *telemetryOptions) flags(f *flag.FlagSet) {
	f.BoolVar(&o.metrics, "metrics", false, "expose Prometheus metrics on the administrator listener")
	f.BoolVar(&o.application, "export-app-metrics", false, "include explicit application metrics and labels in enabled exporters")
	f.BoolVar(&o.jsonLogs, "log-json", false, "write structured coordinator logs to stderr")
	f.StringVar(&o.endpoint, "otlp", "", "OTLP/HTTP JSON collector base URL (disabled by default)")
	f.BoolVar(&o.propagate, "trace-context", false, "pass the OTLP attempt context to commands as TRACEPARENT")
	f.DurationVar(&o.interval, "otlp-interval", 15*time.Second, "OTLP metrics export interval")
}

func (o telemetryOptions) validate(listen string) error {
	if o.application && !o.metrics && o.endpoint == "" {
		return errors.New("--export-app-metrics requires --metrics or --otlp")
	}
	if o.propagate && o.endpoint == "" {
		return errors.New("--trace-context requires --otlp")
	}
	if listen == "" && (o.metrics || o.endpoint != "") {
		return errors.New("metrics and OTLP export require --listen or --project")
	}
	if o.endpoint != "" {
		return otlp.Validate(o.endpoint, o.interval)
	}
	return nil
}

type observation struct {
	*telemetry.Metrics
	scheduler                            *scheduler.Scheduler
	queues                               queueHistory
	simulation                           *simulationRecorder
	studies                              *studyWindow
	traces                               *otlp.Exporter
	propagate                            bool
	app                                  *telemetry.Application
	completed                            chan string
	oldest                               atomic.Int64
	log                                  *slog.Logger
	remote                               bool
	uploaded, downloaded, transferErrors atomic.Uint64
	infrastructure                       func() telemetry.Infrastructure
}

func (o *observation) snapshot() telemetry.Snapshot {
	s := o.Snapshot(o.scheduler)
	if o.infrastructure != nil {
		i := o.infrastructure()
		s.Infrastructure = &i
	}
	return s
}

func (o *observation) completedRun(id string) {
	select {
	case o.completed <- id:
	default: // The durable sweep will pick it up.
	}
}

func (o *observation) export() telemetry.Snapshot {
	s := o.snapshot()
	if o.app != nil {
		s.Application = o.app.Snapshot()
	}
	return s
}

func (o *observation) routes(c *coordinator, mux *http.ServeMux, opts telemetryOptions) error {
	if opts.application {
		o.app = &telemetry.Application{}
	}
	if opts.metrics {
		mux.Handle("GET /metrics", prometheus.Handler(o.export))
	}
	if opts.endpoint != "" {
		exporter, err := otlp.New(opts.endpoint, opts.interval, o.export, func(n uint64) { o.Dropped.Add(n) })
		if err != nil {
			return err
		}
		o.traces = exporter
		o.propagate = opts.propagate
		c.wg.Go(func() { exporter.Run(c.ctx) })
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		c.mu.Lock()
		draining := c.drained != nil
		c.mu.Unlock()
		if _, err := c.store.Revision(ctx); err != nil || c.ctx.Err() != nil || draining {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/telemetry", func(w http.ResponseWriter, _ *http.Request) {
		catalogResponse(w, 200, o.snapshot(), nil)
	})
	return nil
}

func (o *observation) sample(ctx context.Context, db *history.Store) {
	o.queues.record(o.scheduler.QueueCounts())
	events, bytes, oldest, waiting, err := db.Backlog(ctx)
	if err != nil {
		o.Dropped.Add(1)
		return
	}
	o.Sources.Pending.Store(events)
	o.Sources.PendingBytes.Store(bytes)
	o.Runs.Waiting.Store(waiting)
	o.oldest.Store(oldest)
	if err := db.Sample(ctx, sampleAt(o.snapshot())); err != nil {
		o.Dropped.Add(1)
	}
}

func sampleAt(s telemetry.Snapshot) insights.Sample {
	q := s.Scheduler
	return insights.Sample{
		At: time.Now().UnixMicro(), Ready: int64(q.Ready), Running: int64(q.Active), Agents: int64(q.Agents),
		HeapBytes: int64(s.Runtime.HeapBytes), Goroutines: int64(s.Runtime.Goroutines),
		PendingEvents: s.Sources.Pending, PendingBytes: s.Sources.PendingBytes,
		CPUMilli: q.Capacity.CPUMillis, ReservedCPUMilli: q.Used.CPUMillis,
		MemoryBytes: q.Capacity.Memory, ReservedMemory: q.Used.Memory,
	}
}

func (o *observation) live(report *insights.System) {
	s := o.snapshot()
	p := sampleAt(s)
	report.Live = &p
	alert := func(kind, message string) {
		report.Alerts = append(report.Alerts, insights.Alert{Kind: kind, Message: message})
	}
	if s.Scheduler.Blocked.NoAgent > 0 {
		alert("placement", "Queued work has no eligible agent. Check placement requirements and agent connections.")
	}
	if s.Scheduler.OldestReadySeconds > 300 {
		alert("queue", "Work has been ready for more than five minutes. Check queue controls and available capacity.")
	}
	if oldest := o.oldest.Load(); oldest > 0 && time.Since(time.UnixMicro(oldest)) > 5*time.Minute {
		alert("backlog", "A delivery has been pending for more than five minutes. Check paused subscriptions and run capacity.")
	}
	report.Recovery = &insights.RecoveryStats{
		Retries: s.Steps.Retries, Recoveries: s.Steps.Recoveries,
		Indeterminate: s.Steps.Indeterminate, Refusals: s.RecoveryRefusals,
	}
	if s.Steps.Indeterminate > 0 || s.RecoveryRefusals > 0 {
		alert("recovery", "Attempts with uncertain outcomes recorded since startup. Inspect affected runs before repeating work.")
	}
	if s.Dropped > 0 {
		alert("telemetry", fmt.Sprintf("%d telemetry drops since startup. Check collector availability and local storage.", s.Dropped))
	}
}

type measuredResponse struct {
	http.ResponseWriter
	status int
	bytes  uint64
}

func (r *measuredResponse) Unwrap() http.ResponseWriter { return r.ResponseWriter }
func (r *measuredResponse) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}
func (r *measuredResponse) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += uint64(n)
	return n, err
}

type measuredBody struct {
	io.ReadCloser
	bytes uint64
}

func (b *measuredBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	b.bytes += uint64(n)
	return n, err
}

func (o *observation) http(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// WebSocket and EventSource connections have different lifetimes
		// and streaming interfaces from request/response traffic.
		if r.URL.Path == "/api/agent" || r.URL.Path == "/api/events" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		response := &measuredResponse{ResponseWriter: w}
		var body *measuredBody
		if strings.HasPrefix(r.URL.Path, "/api/artifacts/") {
			body = &measuredBody{ReadCloser: r.Body}
			r.Body = body
		}
		next.ServeHTTP(response, r)
		elapsed := time.Since(start)
		o.HTTP.Requests.Add(1)
		o.HTTP.Duration.Observe(elapsed)
		if response.status >= 400 {
			o.HTTP.Errors.Add(1)
		}
		if body != nil {
			o.Storage.ArtifactTime.Observe(elapsed)
			o.Storage.ArtifactBytes.Add(body.bytes + response.bytes)
			if response.status >= 400 {
				o.transferErrors.Add(1)
			} else {
				o.uploaded.Add(body.bytes)
				o.downloaded.Add(response.bytes)
			}
		}
		if strings.HasPrefix(r.URL.Path, "/v1/sources/") {
			o.Sources.IngestionTime.Observe(elapsed)
			switch response.status {
			case http.StatusAccepted: // counted with the durable receipt
			case http.StatusTooManyRequests:
				o.Sources.Saturated.Add(1)
			default:
				o.Sources.Rejected.Add(1)
			}
		}
	})
}

// Keep existing human-readable diagnostics by default. In JSON mode even
// startup and unstructured diagnostic writes are valid JSON lines.
type diagnosticWriter struct{ *slog.Logger }

func (w diagnosticWriter) Write(b []byte) (int, error) {
	w.Info(strings.TrimSuffix(string(b), "\n"))
	return len(b), nil
}

func (c *coordinator) logRun(id string, err error) {
	var waiting *engine.WaitingError
	if errors.Is(err, engine.ErrConflict) {
		return
	}
	if c.obs != nil && c.obs.log != nil {
		switch {
		case errors.As(err, &waiting):
			c.obs.log.Info("run waiting", "run", id, "wakeAt", waiting.WakeAt)
		case err == nil:
			c.obs.log.Info("run finished", "run", id)
		case errors.Is(err, engine.ErrCanceled), errors.Is(err, context.Canceled):
			c.obs.log.Info("run canceled", "run", id)
		default:
			c.obs.log.Error("run failed", "run", id, "indeterminate", errors.Is(err, engine.ErrIndeterminate))
		}
	} else if err == nil {
		fmt.Fprintf(c.logs, "run %q finished\n", id)
	} else if !errors.As(err, &waiting) {
		fmt.Fprintf(c.logs, "run %q: %v\n", id, err)
	}
}
