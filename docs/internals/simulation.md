# Workload and resilience simulation

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Simulation guide](../guides/simulation.md)

How a captured workload becomes a repeatable scheduling experiment.

The [simulator](../../internal/simulation) owns a private scheduler, a virtual
clock and an event heap. No coordinator, execution registry, process
runner or artifact store is attached. Three inputs are independent:

- A [workload](../../internal/simulation/model.go) supplies relative arrivals,
  dependency graphs, timings, policies and complete fleet snapshots.
  Workloads can be synthetic. [Capture](../../internal/simulation/capture.go)
  scans the terminal-run index, closes that cursor and inspects public
  journals one at a time. It keeps only scheduling metadata. An ephemeral
  join on run ID adds optional admission samples. Group numbers preserve
  equality across runs without publishing argument-derived keys.
- A [scenario](../../sdk/simulation.ts) changes the workload. Preparation
  preserves ordering, gaps and coincident arrivals. Fractional demand
  carries across arrivals per pipeline. A longer horizon repeats the
  original window, restoring its opening topology on each boundary.
  Fleet and step overrides apply to every occurrence. Unmodified
  graphs are shared; a scenario cannot mutate a later baseline.
- An optional [local flow](../../internal/orchestration/simulation_flow.go)
  replaces the candidate's graphs. Every arrival uses a new Sobek VM
  and the same promise pump as production. The simulator returns mock
  deliveries on completion, so a `catch` can issue different work.
  Baseline and calibration still replay the original graphs. The
  dashboard accepts scenario data only.

## Sampling and reconstructing work

`--record-simulation` enables a [bounded recorder](../../cmd/nebula/simulation_record.go).
Admissions enter a 1,024-item channel without blocking. The analytics
worker flushes up to 128 rows per statement and checks for fleet changes
every 250 ms. The scheduler timestamps the latest change, returning no
copy if the worker has already seen it. A fast connect/disconnect or
drain/undrain can disappear between reads. Drops increment telemetry.
The [SQLite and PostgreSQL tables](../../internal/history/simulation.go) are
disposable, with bounded pruning and a 30-day history plus the preceding
fleet snapshot. Disabled recording creates no simulation tables.

[Graph reconstruction](../../internal/simulation/capture_graph.go) uses data
and control edges and nested entry/exit joins. Settlement order keeps late
race losers off the path to the winning result. A ready delay subtracts
observed predecessor completion from observed readiness; it never adds the
old queue time to the new queue. Attempt samples retain correlated service,
transfer and backoff times. Timers, external waits and orchestration gaps
hold no leases. Without samples, overlapping observed work gives a lower
bound on relevant fleet capacity. Filtering out competitors can make
that estimate optimistic for the selected pipeline.

## Deterministic scheduling and fault boundaries

The [event loop](../../internal/simulation/clock.go) merges a sorted arrival
cursor with pending events ordered by microsecond, kind and insertion
sequence. At a boundary, finishing commands deliver before control
changes. Simultaneous controls take effect together. After arrivals and
zero-time joins, the [scheduler driver](../../internal/scheduler/driver.go)
dispatches ready work in reservation order. It runs the production
placement, priority, queue, fairness, concurrency and reclaim decisions.
The simulator releases reservations on acknowledgment; losing contact
does not immediately free a running command's permit.

Fault masks layer over the latest snapshot. Disconnects model the
15-second detached execution grace and 30-second receipt deadline.
Crashes interrupt active work. A lost outcome stops the run or consumes
its one allowed recovery repeat; loss of a mutable scope stops the run.
Ordinary failure backoff uses the [engine's retry policy](../../internal/engine/timer.go).
Coordinator and database outages hold grants and commits. Service
recovery spans first onset to final restoration. Workload recovery adds
the time until pending receipts clear and the ready queue returns to its
pre-fault size. Unrecovered intervals are censored at the horizon.

[Analysis](../../internal/simulation/analysis.go) compares equal-duration
baseline and candidate windows. Calibration always compares the original
window. Queue attribution integrates scheduler blocking counts between
events. Critical paths maximize execution time, excluding queue and waits.
A rising minimum among samples in each successive quarter flags growth
over that window. Sensitivity and N−1 replay independent changes against
the candidate. Iterations resample whole historical runs by pipeline;
traffic bursts use a separate random stream from attempt failures.
Trial seeds and report order are independent of worker assignment.

The model does not extrapolate new branches from a recording, replace
recorded child waits with simulated child completions, predict future
cache hits or infer hardware speed from CPU capacity. It excludes
in-progress demand and does not recreate run-level group admission,
coordinator startup or broker behavior. Missing measurements, inferred
capacity and unfinished work belong alongside the projection. A close
calibration alone is not evidence that a different fleet will behave
as predicted.
