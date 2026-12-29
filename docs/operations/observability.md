# Inspect performance and telemetry

[Documentation](../README.md) · [Dashboard](../guides/dashboard.md) · [Monitoring](#monitor-a-coordinator)

Use **Insights** in the [dashboard](../guides/dashboard.md) to compare
runs, find slow steps and investigate failures. On a coordinator, Insights
and monitoring endpoints require [administrator access](access.md).

## Compare two runs

Run the [bundle budget example](../../examples/telemetry/budget.ts) twice
from the repository root with fresh IDs. It needs no handlers or host
command grants.

```sh
nebula run --db demo.db --id web-1 examples/telemetry/budget.ts
nebula run --db demo.db --id web-2 \
  --input '{"sizeKiB":560}' examples/telemetry/budget.ts
nebula insights --db demo.db --since 24h
nebula insights --db demo.db web-1
nebula compare --db demo.db web-1 web-2
nebula ui --db demo.db
```

Both runs pass. In **Run analysis**, `bundle.headroom_kib` moves from
128 to −48. The second run logs a warning: 560 KiB exceeds the 512 KiB
budget.

`insights` and `compare` return JSON. The overview counts terminal runs
**started** in the window. Filter with `--project` and `--pipeline`.
The server indexes completions asynchronously; the CLI catches up first.
Individual analysis and comparison work immediately.

## Investigate a change in Insights

1. **Overview** defaults to seven days. Filter by project, pipeline or
   time and open a finding. **Previous period** compares metrics with the
   preceding interval of equal length.
2. Select a metric and click an interval to filter. **Inspect interval**
   shows its runs; **Clear interval** restores the range. Drag to zoom.
   On a focused chart, use arrows to explore, `Shift` + arrows to select
   and `Enter` to filter or zoom.
3. **Performance** keeps the selection. Sort pipelines or steps by timing,
   reliability, efficiency or resource use. Open a row for examples.
4. **Compare** runs from a finding or pair a failure with its previous
   success. Steps match by qualified name and occurrence even after
   renumbering. Choose either side for attempts, measurements and output.
   **Run analysis** shows the critical path. Share the URL to preserve filters.

On a coordinator, **Compare → Revisions** compares completed runs for
two revisions of one pipeline in range. Swap or replace the two most
recent revisions, or **Compare latest runs** for individual attempts.

### What triggers a finding?

Overview ranks up to 20 findings. At least two failures in the latest ten
non-canceled runs trigger a finding. Other findings compare the latest
five successes with the prior five **within the selected range**,
independent of **Previous period**.

| Metric | Threshold |
| --- | --- |
| Median duration | Up or down by at least 30% and 100 ms |
| Retries | Up by at least 50% and two retries, affecting multiple runs |
| Median queue time | Up by at least 50% and five seconds |
| Median peak memory as a share of the request | At least 90%, up by at least ten percentage points. For repeated calls, use the highest ratio per run. |

### Interpret the measurements

- **Duration** includes durable sleeps. Execution and queue times sum
  attempts, so parallel work can exceed wall time. The critical path
  maximizes measured execution along dependencies, excluding queue
  contention, timers and retry delays. Its frequency is the share of
  timed calls on that path.
- **P50/P95/P99** use nearest rank. Step percentiles count measured calls;
  each sparkline point summarizes one run, including repeated calls. Run
  P95 queue-only time covers waits when work was queued and nothing was
  executing. Step P95 queue uses summed wait per measured call.
- **Success rate** excludes cancellations. First-pass success counts
  passes without a retry among passed and failed runs or calls. Retry time
  counts execution on attempts followed by a retry, excluding recovery and
  preemption. Cache hit rate uses recorded hits and misses only. Older
  history may lack some measurements.
- **Resources** for `exec` and `workspace.exec` include CPU time, peak
  resident memory and storage I/O where supported. Requests reserve
  capacity; a run's peak is its largest measured attempt peak. Delegated
  Linux cgroup v2 measurements cover the group. Fallback accounting uses
  the process wait result and live procfs data for the driver. Short
  commands can miss live samples; final measurements accompany local
  and remote outcomes.

## Record application metrics and logs

```ts
import { counter, gauge, histogram, log } from "@nebula/sdk/telemetry"

const checks = counter("checks", { labels: ["target"] })
const size = gauge("bundle.bytes")
const latency = histogram("request.ms")

// Inside a pipeline:
await checks.inc({ target: "web" })
await size.set(1048576)
await latency.observe(23)
await log.info("Bundle checked", { target: "web", cached: false })
```

**Observations are public run data.** Named runs retain them even with
previews disabled. Keep secrets out of messages, labels and fields.

- Counters accept `inc()` or `add(n)` with a nonnegative delta. Gauges and
  histograms take finite numbers. Supply the declared labels as strings.
  `log.debug`, `info`, `warn` and `error` take a message and optional flat
  JSON fields.
- Names and keys start with an ASCII letter and allow up to 64 ASCII letters,
  digits, dots, underscores or hyphens in total. Per run: 256 metric series,
  8 labels per series, 4,096 records, 8 KiB per JSON record and 1 MiB total.
- Declarations validate immediately. **Await each observation** to record
  it and catch invalid values or exceeded limits. Awaiting the same handle
  twice records once. Observations use no execution slots. Replay checks
  committed records without re-emitting them. In [tests](../../sdk/telemetry.test.ts),
  `simulate()` returns `measurements` and `logs`.

## Monitor a coordinator

```sh
nebula serve --project examples/telemetry --db demo.db --metrics --log-json
```

Stop any local dashboard using port 7331 first. `--log-json` writes
structured diagnostics to stderr. For protected coordinators, configure
the scraper to send `NEBULA_TOKEN` as an administrator bearer token.
Runner, agent and source credentials lack monitoring access.

| GET | Response |
| --- | --- |
| `/healthz` | 204 while the coordinator is live |
| `/readyz` | 204 when history responds and the coordinator is accepting work; 503 while draining or unavailable |
| `/api/telemetry` | Live JSON snapshot |
| `/metrics` | Prometheus text when `--metrics` is enabled |

Try these PromQL queries for failures, queue latency, placement and backlog:

```promql
sum(rate(nebula_runs_failed_total[5m]))
histogram_quantile(0.95, rate(nebula_step_queue_seconds_bucket[5m]))
nebula_scheduler_blocked{reason="no_agent"}
nebula_sources_pending_bytes
```

[Operational counters](../../internal/telemetry/visit.go) reset on restart.
A failure followed by a successful retry increments `nebula_steps_attempts_total`
twice, `nebula_steps_failed_total` once and `nebula_steps_passed_logical_total`
once. `nebula_steps_retries_total` counts scheduled retries. Insights counts
retries with outcomes, so canceling during backoff can make the totals differ.

`nebula_steps_recoveries_total` and Insights `recoveries` count repeats
scheduled after unknown outcomes. `nebula_recovery_refusals_total` counts
requests stopped by a missing or unverifiable outcome. A refusal adds
no attempt.

**Insights → System** covers all projects. Visible relative ranges refresh
every 15 seconds; fixed ranges show the last recorded sample. Alerts and
recovery counters describe the current coordinator. Watch for missing
eligible agents, ready work or pending deliveries older than five minutes,
uncertain outcomes and telemetry drops. Open **Infrastructure → Queues**
for placement and live samples or **Inspect recovered runs** for completed
runs that repeated work.

Gauge averages persist at five-second resolution for six hours, one-minute
for seven days, hourly for 90 days and daily for a year. `nebula ui` can
read them offline. Summaries and observations follow [run retention](storage.md).

### Export traces and application metrics

Add `--otlp http://127.0.0.1:4318` to export OTLP/HTTP JSON. Off loopback,
use HTTPS. Metrics default to `--otlp-interval 15s`. Export is asynchronous
and best effort. Check `nebula_telemetry_dropped_total` for queue overflow,
failed batches and sampling failures.

- Active run segments and attempt spans share a trace ID across restarts.
  Direct launches and shared-source receipts can link an incoming W3C
  `traceparent`. Trigger deliveries link the receipt to each new run.
  `--trace-context` passes `TRACEPARENT` to local and remote commands
  unless already specified.
- Lifecycle logs include run and agent identifiers. Command lines,
  payloads, application logs and process output stay out of these records.
- Exporters receive system metrics by default. `--export-app-metrics`
  opts in to exporting application names and label values as
  `nebula_app_counter_total`, `nebula_app_gauge` and `nebula_app_histogram`.
  The `name` label identifies the metric. Label keys gain `tag_`; `_`
  becomes `__`, `.` becomes `_d` and `-` becomes `_h`. Use distinct names
  for distinct units. The export aggregates up to 256 series across runs
  per coordinator. Overflow leaves per-run observations intact.

## Query Insights over HTTP

Ranges use Unix microseconds, inclusive `from` and exclusive `to`.
HTTP defaults to the last 24 hours; the maximum range is 366 days.

| GET | Parameters |
| --- | --- |
| `/api/insights` | Optional `project`, `pipeline`, `from`, `to`. Use `explore=1` for Overview and Performance, optionally `previous=1`. For runs only use `recent=1` or `recent=recovered`. |
| `/api/insights/run` | `id` |
| `/api/insights/previous` | `id` returns the latest indexed success started strictly earlier in the same project and pipeline, or an empty ID. |
| `/api/insights/compare` | `first` (baseline), `second` (candidate) |
| `/api/insights/revisions` | Coordinator only: `project`, `pipeline`; optional `from`, `to`, `baseRevision`, `candidateRevision` |
| `/api/insights/system` | Optional `from`, `to`. The response gives the chart grouping interval in `intervalUs`. |
| `/api/logs` | `id`, `invocation`, `attempt` for a bounded output excerpt. Requires log access. |

The default overview lists up to 20 recent runs, 20 busiest pipelines and
20 steps ranked by total execution. `explore=1` raises each limit to 100
and groups steps by project, pipeline and qualified name. Revision reports
offer 100 recent revisions plus older selections with runs in range. They
show median execution per timed call for up to 100 steps ranked by total
execution across both revisions.
