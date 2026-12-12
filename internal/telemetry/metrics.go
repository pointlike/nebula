// Package telemetry collects operational metrics for one Nebula instance.
package telemetry

import (
	"runtime/metrics"
	"sync/atomic"

	"nebula/internal/scheduler"
)

// Use the scheduler's fixed buckets throughout, without coupling scheduling
// decisions to the telemetry collectors or to an exporter.
type Histogram = scheduler.DurationHistogram
type HistogramSnapshot = scheduler.DurationSnapshot
type Bucket = scheduler.DurationBucket

// Metrics is safe for concurrent use. The zero value is ready to use; do not
// copy it after first use. All counters are cumulative for this instance.
type Metrics struct {
	Runs struct {
		Started, Passed, Failed, Canceled, LaunchFailures atomic.Uint64
		Waiting                                           atomic.Int64
		Duration                                          Histogram
	}
	Steps struct {
		Attempts, Failed, Retries, Recoveries, Preemptions, Indeterminate, CacheHits atomic.Uint64
		PassedLogical, FailedLogical                                                 atomic.Uint64
		Duration, QueueTime                                                          Histogram
	}
	Signals struct {
		Registered, Received, TimedOut atomic.Uint64
	}
	Sources struct {
		Accepted, Duplicates, Rejected, Saturated atomic.Uint64
		Pending, PendingBytes                     atomic.Int64
		IngestionTime                             Histogram
	}
	Storage struct {
		AppendDuration, ArtifactTime                 Histogram
		AppendErrors, CheckpointBytes, ArtifactBytes atomic.Uint64
	}
	HTTP struct {
		Requests, Errors atomic.Uint64
		Duration         Histogram
	}
	CompileTime, ReplayTime, TriggerTime      Histogram
	DeliveryLag, ScheduleLag                  Histogram
	ReplayedEvents, RecoveryRefusals, Dropped atomic.Uint64
}

func New() *Metrics { return &Metrics{} }

// Snapshot contains only aggregate, JSON-safe values. The groups are sampled
// independently: an export never stalls a writer waiting for another group.
type Snapshot struct {
	Infrastructure   *Infrastructure   `json:"infrastructure,omitempty"`
	Application      []Series          `json:"-"`
	Runs             RunStats          `json:"runs"`
	Steps            StepStats         `json:"steps"`
	Signals          SignalStats       `json:"signals"`
	Sources          SourceStats       `json:"sources"`
	Storage          StorageStats      `json:"storage"`
	HTTP             HTTPStats         `json:"http"`
	CompileTime      HistogramSnapshot `json:"compileTime"`
	ReplayTime       HistogramSnapshot `json:"replayTime"`
	TriggerTime      HistogramSnapshot `json:"triggerTime"`
	DeliveryLag      HistogramSnapshot `json:"deliveryLag"`
	ScheduleLag      HistogramSnapshot `json:"scheduleLag"`
	ReplayedEvents   uint64            `json:"replayedEvents"`
	RecoveryRefusals uint64            `json:"recoveryRefusals"`
	Dropped          uint64            `json:"dropped"`
	Scheduler        scheduler.Stats   `json:"scheduler"`
	Runtime          RuntimeStats      `json:"runtime"`
}

type Infrastructure struct {
	Term           int64 `json:"term"`
	DatabaseMicros int64 `json:"databaseMicros"`
	Recovering     int   `json:"recovering"`
	Transfers      struct {
		Uploaded   uint64 `json:"uploaded"`
		Downloaded uint64 `json:"downloaded"`
		Failures   uint64 `json:"failures"`
	} `json:"transfers"`
}

type RunStats struct {
	LaunchFailures uint64            `json:"launchFailures"`
	Started        uint64            `json:"started"`
	Passed         uint64            `json:"passed"`
	Failed         uint64            `json:"failed"`
	Canceled       uint64            `json:"canceled"`
	Waiting        int64             `json:"waiting"`
	Duration       HistogramSnapshot `json:"duration"`
}

type StepStats struct {
	Attempts      uint64            `json:"attempts"`
	Failed        uint64            `json:"failed"`
	Retries       uint64            `json:"retries"`
	Recoveries    uint64            `json:"recoveries"`
	Preemptions   uint64            `json:"preemptions"`
	Indeterminate uint64            `json:"indeterminate"`
	CacheHits     uint64            `json:"cacheHits"`
	PassedLogical uint64            `json:"passedLogical"`
	FailedLogical uint64            `json:"failedLogical"`
	Duration      HistogramSnapshot `json:"duration"`
	QueueTime     HistogramSnapshot `json:"queueTime"`
}

type SignalStats struct {
	Registered uint64 `json:"registered"`
	Received   uint64 `json:"received"`
	TimedOut   uint64 `json:"timedOut"`
}

type SourceStats struct {
	Accepted      uint64            `json:"accepted"`
	Duplicates    uint64            `json:"duplicates"`
	Rejected      uint64            `json:"rejected"`
	Saturated     uint64            `json:"saturated"`
	Pending       int64             `json:"pending"`
	PendingBytes  int64             `json:"pendingBytes"`
	IngestionTime HistogramSnapshot `json:"ingestionTime"`
}

type StorageStats struct {
	AppendDuration  HistogramSnapshot `json:"appendDuration"`
	AppendErrors    uint64            `json:"appendErrors"`
	CheckpointBytes uint64            `json:"checkpointBytes"`
	ArtifactBytes   uint64            `json:"artifactBytes"`
	ArtifactTime    HistogramSnapshot `json:"artifactTime"`
}

type HTTPStats struct {
	Requests uint64            `json:"requests"`
	Errors   uint64            `json:"errors"`
	Duration HistogramSnapshot `json:"duration"`
}

type RuntimeStats struct {
	Goroutines  uint64 `json:"goroutines"`
	GOMAXPROCS  uint64 `json:"gomaxprocs"`
	HeapBytes   uint64 `json:"heapBytes"`
	HeapObjects uint64 `json:"heapObjects"`
	GCCycles    uint64 `json:"gcCycles"`
}

func runtimeStats() RuntimeStats {
	samples := []metrics.Sample{
		{Name: "/sched/goroutines:goroutines"},
		{Name: "/sched/gomaxprocs:threads"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/heap/objects:objects"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(samples)
	return RuntimeStats{
		Goroutines: samples[0].Value.Uint64(), GOMAXPROCS: samples[1].Value.Uint64(),
		HeapBytes: samples[2].Value.Uint64(), HeapObjects: samples[3].Value.Uint64(),
		GCCycles: samples[4].Value.Uint64(),
	}
}

// Snapshot samples the Go runtime and, when present, the scheduler. A nil
// scheduler yields zeroes with the same histogram bounds and series names.
func (m *Metrics) Snapshot(s *scheduler.Scheduler) Snapshot {
	var sched scheduler.Stats
	if s != nil {
		sched = s.Stats()
	} else {
		sched.DecisionDuration = new(Histogram).Snapshot()
	}
	return Snapshot{
		Runs: RunStats{
			LaunchFailures: m.Runs.LaunchFailures.Load(),
			Started:        m.Runs.Started.Load(), Passed: m.Runs.Passed.Load(),
			Failed: m.Runs.Failed.Load(), Canceled: m.Runs.Canceled.Load(),
			Waiting: m.Runs.Waiting.Load(), Duration: m.Runs.Duration.Snapshot(),
		},
		Steps: StepStats{
			Attempts: m.Steps.Attempts.Load(), Failed: m.Steps.Failed.Load(),
			Retries: m.Steps.Retries.Load(), Recoveries: m.Steps.Recoveries.Load(),
			Preemptions:   m.Steps.Preemptions.Load(),
			Indeterminate: m.Steps.Indeterminate.Load(), CacheHits: m.Steps.CacheHits.Load(),
			PassedLogical: m.Steps.PassedLogical.Load(), FailedLogical: m.Steps.FailedLogical.Load(),
			Duration: m.Steps.Duration.Snapshot(), QueueTime: m.Steps.QueueTime.Snapshot(),
		},
		Signals: SignalStats{
			Registered: m.Signals.Registered.Load(),
			Received:   m.Signals.Received.Load(), TimedOut: m.Signals.TimedOut.Load(),
		},
		Sources: SourceStats{
			Accepted: m.Sources.Accepted.Load(), Duplicates: m.Sources.Duplicates.Load(),
			Rejected: m.Sources.Rejected.Load(), Saturated: m.Sources.Saturated.Load(),
			Pending: m.Sources.Pending.Load(), PendingBytes: m.Sources.PendingBytes.Load(),
			IngestionTime: m.Sources.IngestionTime.Snapshot(),
		},
		Storage: StorageStats{
			AppendDuration:  m.Storage.AppendDuration.Snapshot(),
			AppendErrors:    m.Storage.AppendErrors.Load(),
			CheckpointBytes: m.Storage.CheckpointBytes.Load(), ArtifactBytes: m.Storage.ArtifactBytes.Load(),
			ArtifactTime: m.Storage.ArtifactTime.Snapshot(),
		},
		HTTP: HTTPStats{
			Requests: m.HTTP.Requests.Load(), Errors: m.HTTP.Errors.Load(),
			Duration: m.HTTP.Duration.Snapshot(),
		},
		CompileTime: m.CompileTime.Snapshot(), ReplayTime: m.ReplayTime.Snapshot(),
		TriggerTime: m.TriggerTime.Snapshot(), DeliveryLag: m.DeliveryLag.Snapshot(),
		ScheduleLag: m.ScheduleLag.Snapshot(), ReplayedEvents: m.ReplayedEvents.Load(),
		RecoveryRefusals: m.RecoveryRefusals.Load(),
		Dropped:          m.Dropped.Load(), Scheduler: sched, Runtime: runtimeStats(),
	}
}
