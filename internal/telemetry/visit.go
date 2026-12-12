package telemetry

import (
	"strconv"

	"nebula/internal/scheduler"
)

// All operational histograms have identical, fixed bounds. Format each bound
// once, not once per histogram on every scrape.
var durationLabels = func() []string {
	h := new(Histogram).Snapshot()
	labels := make([]string, len(h.Buckets))
	for i, b := range h.Buckets {
		labels[i] = strconv.FormatFloat(b.LE, 'f', -1, 64)
	}
	return labels
}()

// Visit supplies the same bounded series to all exporters. Labels are
// read-only and valid only during fn. Each family is contiguous; histograms
// emit cumulative _bucket samples (including +Inf), then _sum and _count.
func (s Snapshot) Visit(fn func(name, help, kind string, labels map[string]string, value float64)) {
	visitApplication(s.Application, fn)
	counter := func(name, help string, n uint64) {
		fn(name, help, "counter", nil, float64(n))
	}
	gauge := func(name, help string, value float64) {
		fn(name, help, "gauge", nil, value)
	}
	if i := s.Infrastructure; i != nil {
		gauge("nebula_coordinator_epoch", "Current PostgreSQL leadership epoch (zero for SQLite).", float64(i.Term))
		gauge("nebula_coordinator_renewal_seconds", "Latency of the last successful leadership renewal.", float64(i.DatabaseMicros)/1e6)
		gauge("nebula_recovering_attempts", "Remote authorizations awaiting reconciliation.", float64(i.Recovering))
		counter("nebula_archive_upload_bytes_total", "Archive bytes uploaded.", i.Transfers.Uploaded)
		counter("nebula_archive_download_bytes_total", "Archive bytes downloaded.", i.Transfers.Downloaded)
		counter("nebula_archive_failures_total", "Failed archive requests.", i.Transfers.Failures)
	}
	le := make(map[string]string, 1)
	histogram := func(name, help string, h HistogramSnapshot) {
		bucket := name + "_bucket"
		for i, b := range h.Buckets {
			le["le"] = durationLabels[i]
			fn(bucket, help, "histogram", le, float64(b.Count))
		}
		le["le"] = "+Inf"
		fn(bucket, help, "histogram", le, float64(h.Count))
		fn(name+"_sum", help, "histogram", nil, h.SumSeconds)
		fn(name+"_count", help, "histogram", nil, float64(h.Count))
	}

	counter("nebula_runs_started_total", "Pipeline runs started.", s.Runs.Started)
	counter("nebula_launch_failures_total", "Catalog submissions that failed before execution.", s.Runs.LaunchFailures)
	counter("nebula_runs_passed_total", "Pipeline runs passed.", s.Runs.Passed)
	counter("nebula_runs_failed_total", "Pipeline runs failed.", s.Runs.Failed)
	counter("nebula_runs_canceled_total", "Pipeline runs canceled.", s.Runs.Canceled)
	gauge("nebula_runs_waiting", "Pipeline runs waiting.", float64(s.Runs.Waiting))
	histogram("nebula_run_duration_seconds", "Pipeline run duration in seconds.", s.Runs.Duration)

	counter("nebula_steps_attempts_total", "Step execution attempts.", s.Steps.Attempts)
	counter("nebula_steps_failed_total", "Failed step attempts.", s.Steps.Failed)
	counter("nebula_steps_retries_total", "Step retries scheduled after known failures.", s.Steps.Retries)
	counter("nebula_steps_recoveries_total", "Step repeats scheduled after missing outcomes.", s.Steps.Recoveries)
	counter("nebula_steps_preemptions_total", "Step preemptions.", s.Steps.Preemptions)
	counter("nebula_steps_indeterminate_total", "Step attempts with indeterminate outcomes.", s.Steps.Indeterminate)
	counter("nebula_steps_cache_hits_total", "Steps satisfied from cache.", s.Steps.CacheHits)
	counter("nebula_steps_passed_logical_total", "Logical steps passed.", s.Steps.PassedLogical)
	counter("nebula_steps_failed_logical_total", "Logical steps failed.", s.Steps.FailedLogical)
	histogram("nebula_step_duration_seconds", "Step execution duration in seconds.", s.Steps.Duration)
	histogram("nebula_step_queue_seconds", "Time steps spent queued in seconds.", s.Steps.QueueTime)

	counter("nebula_signals_registered_total", "External signal waits registered.", s.Signals.Registered)
	counter("nebula_signals_received_total", "Signal waits resolved with a message.", s.Signals.Received)
	counter("nebula_signals_timed_out_total", "Signal waits resolved by timeout.", s.Signals.TimedOut)

	counter("nebula_sources_accepted_total", "Accepted source events.", s.Sources.Accepted)
	counter("nebula_sources_duplicates_total", "Duplicate source events.", s.Sources.Duplicates)
	counter("nebula_sources_rejected_total", "Rejected source events.", s.Sources.Rejected)
	counter("nebula_sources_saturated_total", "Source deliveries refused due to saturation.", s.Sources.Saturated)
	gauge("nebula_sources_pending", "Pending source events.", float64(s.Sources.Pending))
	gauge("nebula_sources_pending_bytes", "Bytes of pending source events.", float64(s.Sources.PendingBytes))
	histogram("nebula_source_ingestion_seconds", "Source event ingestion duration in seconds.", s.Sources.IngestionTime)

	counter("nebula_storage_append_errors_total", "Failed history appends.", s.Storage.AppendErrors)
	histogram("nebula_storage_append_duration_seconds", "History append duration in seconds.", s.Storage.AppendDuration)
	counter("nebula_storage_checkpoint_bytes_total", "Checkpoint bytes written.", s.Storage.CheckpointBytes)
	counter("nebula_storage_artifact_bytes_total", "Artifact bytes transferred.", s.Storage.ArtifactBytes)
	histogram("nebula_storage_artifact_duration_seconds", "Artifact transfer duration in seconds.", s.Storage.ArtifactTime)
	counter("nebula_http_requests_total", "HTTP requests.", s.HTTP.Requests)
	counter("nebula_http_errors_total", "HTTP error responses.", s.HTTP.Errors)
	histogram("nebula_http_duration_seconds", "HTTP request duration in seconds.", s.HTTP.Duration)

	histogram("nebula_compile_duration_seconds", "Pipeline compilation duration in seconds.", s.CompileTime)
	histogram("nebula_replay_duration_seconds", "History replay duration in seconds.", s.ReplayTime)
	counter("nebula_replayed_events_total", "History events replayed.", s.ReplayedEvents)
	counter("nebula_recovery_refusals_total", "Recovery requests refused for lack of a verified outcome.", s.RecoveryRefusals)
	histogram("nebula_trigger_duration_seconds", "Trigger evaluation duration in seconds.", s.TriggerTime)
	histogram("nebula_delivery_lag_seconds", "Time from event receipt to run submission in seconds.", s.DeliveryLag)
	histogram("nebula_schedule_lag_seconds", "Time from scheduled instant to receipt in seconds.", s.ScheduleLag)
	counter("nebula_telemetry_dropped_total", "Dropped telemetry records.", s.Dropped)

	q := s.Scheduler
	gauge("nebula_scheduler_runs", "Runs registered with the scheduler.", float64(q.Runs))
	gauge("nebula_scheduler_active_runs", "Runs with outstanding leases.", float64(q.ActiveRuns))
	gauge("nebula_scheduler_active", "Outstanding scheduler leases, including offers.", float64(q.Active))
	gauge("nebula_scheduler_ready", "Requests awaiting a lease.", float64(q.Ready))
	gauge("nebula_scheduler_max_ready", "Ready request limit, or zero when unlimited.", float64(q.MaxReady))
	gauge("nebula_scheduler_queues", "Configured scheduling queues.", float64(q.Queues))
	gauge("nebula_scheduler_paused_queues", "Paused scheduling queues.", float64(q.PausedQueues))
	gauge("nebula_scheduler_agents", "Registered agents, including draining agents.", float64(q.Agents))
	gauge("nebula_scheduler_draining_agents", "Registered agents draining.", float64(q.DrainingAgents))
	gauge("nebula_scheduler_oldest_ready_seconds", "Age of the oldest ready request in seconds.", q.OldestReadySeconds)
	gauge("nebula_scheduler_held_disk_bytes", "Disk bytes retained by workspaces.", float64(q.HeldDiskBytes))
	counter("nebula_scheduler_reservations_total", "Scheduler leases granted.", q.Reservations)
	histogram("nebula_scheduler_decision_duration_seconds", "Time spent scheduling a nonempty backlog per pass in seconds.", q.DecisionDuration)

	resources := func(name, help string, r scheduler.Resources) {
		gauge(name+"_cpu_millis", help+" in millicores.", float64(r.CPUMillis))
		gauge(name+"_memory_bytes", help+" in memory bytes.", float64(r.Memory))
		gauge(name+"_disk_bytes", help+" in disk bytes.", float64(r.Disk))
	}
	resources("nebula_scheduler_capacity", "Registered agent capacity", q.Capacity)
	resources("nebula_scheduler_used", "Allocated agent resources", q.Used)
	resources("nebula_scheduler_reserved", "Critical work reserve", q.Reserved)

	reason := make(map[string]string, 1)
	blocked := func(why string, n int) {
		reason["reason"] = why
		fn("nebula_scheduler_blocked", "Ready requests by blocking gate on the last scheduling pass.", "gauge", reason, float64(n))
	}
	blocked("no_agent", q.Blocked.NoAgent)
	blocked("capacity", q.Blocked.Capacity)
	blocked("queue_paused", q.Blocked.QueuePaused)
	blocked("queue_limit", q.Blocked.QueueLimit)
	blocked("run_limit", q.Blocked.RunLimit)
	blocked("concurrency", q.Blocked.Concurrency)
	blocked("canceled", q.Blocked.Canceled)

	gauge("nebula_go_goroutines", "Live Go goroutines.", float64(s.Runtime.Goroutines))
	gauge("nebula_go_gomaxprocs", "Go execution parallelism.", float64(s.Runtime.GOMAXPROCS))
	gauge("nebula_go_heap_bytes", "Bytes occupied by Go heap objects.", float64(s.Runtime.HeapBytes))
	gauge("nebula_go_heap_objects", "Live Go heap objects.", float64(s.Runtime.HeapObjects))
	counter("nebula_go_gc_cycles_total", "Completed Go garbage collection cycles.", s.Runtime.GCCycles)
}
