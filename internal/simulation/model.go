// Package simulation models workloads in virtual time with the production
// scheduler. Workloads contain scheduling metadata, never command payloads.
package simulation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

const Version = 1

// Duration uses microseconds internally and Go duration strings on the wire.
type Duration int64

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal((time.Duration(d) * time.Microsecond).String())
}
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil || v < 0 || v%time.Microsecond != 0 {
		return fmt.Errorf("expected a nonnegative duration in whole microseconds, got %q", s)
	}
	*d = Duration(v.Microseconds())
	return nil
}

// All times ending in Us are relative to the start of the window, except FromUs.
type Workload struct {
	Version    int               `json:"version"`
	FromUs     int64             `json:"fromUs,omitempty"`
	DurationUs int64             `json:"durationUs"`
	Agents     []scheduler.Agent `json:"agents"`
	Config     scheduler.Config  `json:"config,omitempty"`
	Drained    []string          `json:"drained,omitempty"`
	Paused     []string          `json:"paused,omitempty"`
	Changes    []FleetChange     `json:"changes,omitempty"`
	Runs       []Run             `json:"runs"`
	Warnings   []string          `json:"warnings,omitempty"`
	Rejected   int               `json:"rejected,omitempty"`
}

type FleetChange struct {
	AtUs    int64             `json:"atUs"`
	Agents  []scheduler.Agent `json:"agents"`
	Drained []string          `json:"drained,omitempty"`
	Paused  []string          `json:"paused,omitempty"`
	Config  scheduler.Config  `json:"config,omitempty"`
}

// RunPolicy comes from optional coordinator sampling, keyed by run ID
// only while joining it to public journal events.
type RunPolicy struct {
	Policy      scheduler.Policy `json:"policy"`
	Parallelism int              `json:"parallelism"`
	Scope       *scheduler.Scope `json:"scope,omitempty"`
	SubmittedUs int64            `json:"submittedUs"`
}

type Run struct {
	Pipeline    string           `json:"pipeline"` // project/pipeline or standalone entry name
	AtUs        int64            `json:"atUs"`
	Policy      scheduler.Policy `json:"policy,omitempty"`
	Parallelism int              `json:"parallelism,omitempty"`
	Scope       *scheduler.Scope `json:"scope,omitempty"`
	Steps       []Step           `json:"steps"`
	ObservedUs  int64            `json:"observedUs,omitempty"` // observed elapsed time
	Outcome     string           `json:"outcome,omitempty"`    // recorded terminal status
	TailUs      int64            `json:"tailUs,omitempty"`     // time after last dependency
}

// After refers to one-based positions in Run.Steps. A wait or join holds no lease.
// DelayUs is the gap after all dependencies become available, excluding queueing.
type Step struct {
	Name       string             `json:"name"`
	Handler    string             `json:"handler,omitempty"` // defaults to Name
	After      []int              `json:"after,omitempty"`
	DelayUs    int64              `json:"delayUs,omitempty"`
	DurationUs int64              `json:"durationUs"`
	TransferUs int64              `json:"transferUs,omitempty"` // included in DurationUs
	Wait       bool               `json:"wait,omitempty"`
	Workspace  int                `json:"workspace,omitempty"` // nonzero binds to one virtual agent
	Options    *scheduler.Options `json:"options,omitempty"`
	Retry      *engine.Retry      `json:"retry,omitempty"`
	Recovery   string             `json:"recovery,omitempty"`
	Attempts   []Sample           `json:"attempts,omitempty"` // optional correlated historical samples
}

type Sample struct {
	DurationUs int64           `json:"durationUs"`
	TransferUs int64           `json:"transferUs,omitempty"`
	Status     string          `json:"status,omitempty"`  // passed, failed, canceled, timeout, interrupted, preempted
	Failure    *engine.Failure `json:"failure,omitempty"` // failed without details means handler
	BackoffUs  int64           `json:"backoffUs,omitempty"`
}

type Scenario struct {
	Name          string                     `json:"name,omitempty"`
	Baseline      Baseline                   `json:"baseline,omitempty"`
	Duration      Duration                   `json:"duration,omitempty"`
	Seed          int64                      `json:"seed,omitempty"`
	Iterations    int                        `json:"iterations,omitempty"`
	Frequency     float64                    `json:"frequency,omitempty"` // global multiplier (0 defaults to 1)
	Workload      map[string]Load            `json:"workload,omitempty"`
	Fleet         map[string]Pool            `json:"fleet,omitempty"`
	Remove        []string                   `json:"remove,omitempty"`
	Add           []scheduler.Agent          `json:"add,omitempty"`
	Steps         map[string]Modification    `json:"steps,omitempty"`
	Queues        map[string]scheduler.Queue `json:"queues,omitempty"`
	Preempt       *bool                      `json:"preempt,omitempty"`
	TransferSpeed float64                    `json:"transferSpeed,omitempty"`
	Faults        []Fault                    `json:"faults,omitempty"`
	Sweep         []float64                  `json:"sweep,omitempty"`
	Sensitivity   bool                       `json:"sensitivity,omitempty"`
	NMinusOne     bool                       `json:"nMinusOne,omitempty"`
	Expectations  Expectations               `json:"expectations,omitempty"`
}
type Baseline struct {
	History  string `json:"history,omitempty"`
	Project  string `json:"project,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
}
type Load struct {
	Frequency   *float64 `json:"frequency,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	Queue       string   `json:"queue,omitempty"`
	Parallelism int      `json:"parallelism,omitempty"`
}
type Pool struct {
	Replicas      *int                 `json:"replicas,omitempty"`
	ExtraReplicas int                  `json:"extraReplicas,omitempty"` // relative to each recorded snapshot
	Slots         int                  `json:"slots,omitempty"`
	Capacity      *scheduler.Resources `json:"capacity,omitempty"`
}
type Modification struct {
	Multiplier  float64                `json:"multiplier,omitempty"` // duration multiplier
	Resources   *scheduler.Resources   `json:"resources,omitempty"`
	Concurrency *scheduler.Concurrency `json:"concurrency,omitempty"`
	Retry       *RetryOverride         `json:"retry,omitempty"`
}

// RetryOverride is an author-supplied policy. Only scenario input gets the
// SDK default; decoding a captured Step must preserve its recorded delays.
type RetryOverride engine.Retry

func (r *RetryOverride) UnmarshalJSON(data []byte) error {
	policy := engine.Retry{MaxDelayMs: engine.DefaultMaxDelayMs}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&policy); err != nil {
		return err
	}
	*r = RetryOverride(policy)
	return nil
}

func (r *RetryOverride) policy() *engine.Retry { return (*engine.Retry)(r) }

type Fault struct {
	At          Duration `json:"at,omitempty"`
	Duration    Duration `json:"duration,omitempty"` // zero means through end
	Type        string   `json:"type"`               // disconnect, crash, drain, latency, failure, timeout, outage, burst
	ExitCode    *int     `json:"exitCode,omitempty"` // failure: inject a process exit instead of a handler error
	Agent       string   `json:"agent,omitempty"`
	Pool        string   `json:"pool,omitempty"`
	Label       string   `json:"label,omitempty"`
	Step        string   `json:"step,omitempty"`
	Pipeline    string   `json:"pipeline,omitempty"`
	Storage     string   `json:"storage,omitempty"`
	Service     string   `json:"service,omitempty"` // coordinator, database, network
	Multiplier  float64  `json:"multiplier,omitempty"`
	Probability *float64 `json:"probability,omitempty"`
}
type Expectations struct {
	P95Duration       string   `json:"p95Duration,omitempty"`
	MaxUnfinished     *int     `json:"maxUnfinished,omitempty"`
	MaxBacklog        *int     `json:"maxBacklog,omitempty"`
	IndeterminateRuns *int     `json:"indeterminateRuns,omitempty"`
	FailedRuns        *int     `json:"failedRuns,omitempty"`
	RecoveryTime      string   `json:"recoveryTime,omitempty"`
	MinThroughput     *float64 `json:"minThroughput,omitempty"`
}

type Options struct {
	Seed        int64
	Faults      []Fault
	TraceLimit  int
	MaxAttempts int
	MaxItems    int // optional tighter expansion budget for interactive studies
	Flow        Factory
}

// Outcome is a final delivery to dynamic orchestration. A queue timeout
// has no physical attempt, even if an earlier attempt scheduled a retry.
type Outcome struct {
	Status  string
	Attempt int
	Failure *engine.Failure
}

// Optional local-only dynamic orchestration. Advance(0, Outcome{}) starts a run;
// subsequent calls deliver a final step outcome by its 1-based append index.
// A nonempty terminal status ends the flow after previously issued work drains.
type Factory func(context.Context, Run) (Flow, error)
type Flow interface {
	Advance(index int, outcome Outcome) (issued []Step, terminal string, err error)
	Close()
}

type Metrics struct {
	Arrivals           int     `json:"arrivals"`
	Completed          int     `json:"completed"`
	Passed             int     `json:"passed"`
	Failed             int     `json:"failed"`
	Indeterminate      int     `json:"indeterminate"`
	Unfinished         int     `json:"unfinished"`
	Attempts           int     `json:"attempts"`
	Retries            int     `json:"retries"`
	Recoveries         int     `json:"recoveries"`
	Preemptions        int     `json:"preemptions"`
	Throughput         float64 `json:"throughput"` // terminal runs per hour within window
	P50Us              int64   `json:"p50Us"`
	P95Us              int64   `json:"p95Us"`
	P99Us              int64   `json:"p99Us"`
	QueueUs            int64   `json:"queueUs"` // aggregate wait
	WastedUs           int64   `json:"wastedUs"`
	MaxBacklog         int     `json:"maxBacklog"` // waiting attempts
	Backlog            int     `json:"backlog"`    // waiting at horizon
	Blocked            int     `json:"blocked"`    // attempts with no possible placement at horizon
	ServiceRecoveryUs  int64   `json:"serviceRecoveryUs,omitempty"`
	WorkloadRecoveryUs int64   `json:"workloadRecoveryUs,omitempty"`
	RecoveryUs         int64   `json:"recoveryUs,omitempty"` // time from first fault to baseline queue after last fault
	Unrecovered        bool    `json:"unrecovered,omitempty"`
	GrowingQueue       bool    `json:"growingQueue,omitempty"`
}
type Result struct {
	Metrics
	Agents    []AgentStats     `json:"agents,omitempty"`
	Steps     []StepStats      `json:"steps,omitempty"`
	Pipelines []PipelineStats  `json:"pipelines,omitempty"`
	Waiting   map[string]int64 `json:"waiting,omitempty"` // aggregate virtual us by blocking reason
	Series    []Point          `json:"series,omitempty"`
	Trace     []Event          `json:"trace,omitempty"`
	Truncated bool             `json:"truncated,omitempty"`
	Warnings  []string         `json:"warnings,omitempty"`
}
type AgentStats struct {
	ID          string  `json:"id"`
	Pool        string  `json:"pool"`
	Attempts    int     `json:"attempts"`
	BusyUs      int64   `json:"busyUs"`
	Utilization float64 `json:"utilization"` // 0..1
}
type StepStats struct {
	Name        string `json:"name"`
	Attempts    int    `json:"attempts"`
	ExecutionUs int64  `json:"executionUs"`
	QueueUs     int64  `json:"queueUs"`
	CriticalUs  int64  `json:"criticalUs"` // aggregate contribution on simulated critical paths
}
type PipelineStats struct {
	Pipeline  string `json:"pipeline"`
	Arrivals  int    `json:"arrivals"`
	Completed int    `json:"completed"`
	Failed    int    `json:"failed"`
	P95Us     int64  `json:"p95Us"`
}
type Point struct {
	AtUs      int64 `json:"atUs"`
	Running   int   `json:"running"`
	Queued    int   `json:"queued"`
	Completed int   `json:"completed"`
}
type Event struct {
	AtUs       int64  `json:"atUs"`
	Type       string `json:"type"`
	Run        int    `json:"run,omitempty"` // 1-based in prepared workload
	Pipeline   string `json:"pipeline,omitempty"`
	Step       string `json:"step,omitempty"`
	Invocation int    `json:"invocation,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Running    int    `json:"running"`
	Queued     int    `json:"queued"`
}

type Report struct {
	Name         string        `json:"name,omitempty"`
	DurationUs   int64         `json:"durationUs"`
	Seed         int64         `json:"seed"`
	Observed     *Metrics      `json:"observed,omitempty"`
	Baseline     Metrics       `json:"baseline"`
	Candidate    Result        `json:"candidate"`
	Calibration  []Deviation   `json:"calibration,omitempty"`
	Comparisons  []Comparison  `json:"comparisons,omitempty"`
	Distribution *Distribution `json:"distribution,omitempty"`
	Violations   []string      `json:"violations,omitempty"`
	Findings     []string      `json:"findings,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
}
type Deviation struct {
	Metric    string   `json:"metric"`
	Actual    float64  `json:"actual"`
	Simulated float64  `json:"simulated"`
	ErrorPct  *float64 `json:"errorPct,omitempty"`
}
type Comparison struct {
	Kind    string   `json:"kind"` // sweep, step, pool, removal
	Target  string   `json:"target"`
	Stalled []string `json:"stalled,omitempty"`
	Metrics
}
type Distribution struct {
	Iterations        int     `json:"iterations"`
	PassRate          float64 `json:"passRate"` // fraction satisfying all assertions
	IndeterminateRisk float64 `json:"indeterminateRisk"`
	P50RecoveryUs     int64   `json:"p50RecoveryUs"`
	P95RecoveryUs     int64   `json:"p95RecoveryUs"`
	P99RecoveryUs     int64   `json:"p99RecoveryUs"`
	P95Backlog        int     `json:"p95Backlog"`
}
