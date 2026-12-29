# Run history in the dashboard

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Observability](../operations/observability.md)

How live progress and durable records become a consistent view of each run.

## Local observation and control

The [application service](../../internal/runs/service.go) projects history for both
`nebula inspect` and the [embedded dashboard](../../internal/dashboard/server.go).
It combines the engine's validated trace with live progress for outstanding
attempts only. Run and handler timestamps are Unix microseconds. Queue time
starts at readiness or fast-path dispatch, including its commit and any wait for a worker slot.
Execution time includes the handler's setup and cleanup. Pipeline and join
nodes have no physical handler duration. Input, output and error previews
are capped at 16 KiB each. Replay ignores previews and uses the original
timestamps for timer and backoff decisions.

The [recorder](../../internal/runs/record.go) starts after the writer's first new
commit. It associates stdout, stderr, cache messages and `log` writes with
invocation IDs and attempt numbers and batches them outside the journal. Capture stops after
1 MiB or 8,192 writes per execution. An abrupt exit can lose buffered logs.
An independent `activity` row holds a heartbeat, provisional worker
states and the cancellation request. The monitor polls every 400 ms and
refreshes the heartbeat on changes or every two seconds. After five seconds
without a heartbeat, the UI treats an active run as interrupted. A suspended
run needs no heartbeat. An interruption is an observation, never permission
to dispatch an attempt again.

`nebula ui` serves the [Solid.js 2 and Zag dashboard](../../web/src/main.tsx)
on loopback. Go embeds the application, lazy-loaded pages, icons and
font. `GET /api/me` returns 204 for standalone history, which opens on
the Runs list. A coordinator supplies an identity or requires sign-in.
Its overview uses the authorized history and catalog; administrators
also see a fleet snapshot. The sidebar, account menu, command search and
deep links use the same [permission-filtered routes](../../web/src/Navigation.tsx).
The sidebar derives projects from the authorized pipeline catalog. It shows
four at a time and renders at most 32 matches in the project picker.
[Project and phase links](../../web/src/navRoutes.ts) keep the selected scope
in the URL so bookmarks and browser history restore it.
Personal credentials come from `GET /api/tokens`. Administration pages
load the directory on demand with `GET /api/access` and reuse one snapshot
as the administrator moves between directory views.
The [directory controls](../../web/src/AdminUI.tsx) page that snapshot locally
and bound the number of mounted rows and suggestions. The server checks
each request independently.

The [history stream](../../web/src/history.tsx) starts with up to 50 summaries and
sends deltas until the window changes. SQLite's connection-local
`data_version` detects external commits. Reconnection starts with a
fresh snapshot. A selected run stays subscribed outside the window.
The Runs page and search reuse the first page. Filters and older pages
open a separate stream only while needed. A policy change ends the
subscription. Refreshing the session disposes protected run data even
when the user's name and journal version stay the same.

The [event handler](../../internal/dashboard/event_pages.go) shares one read of
the default 50-row page for at most 350 ms. The journal revision, catalog
version and full list grants must match. A heartbeat deadline can shorten
that interval. Each subscriber still samples live scheduling state, reads
any off-page selection separately and checks access before sending. Filtered
requests bypass sharing. A canceled reader cannot end another subscription.

The [Runs list](../../web/src/Runs.tsx) opts into global history with
`history=1` on filtered and older pages. A pipeline filter there includes
child runs. Pipeline details keep their launch-only semantics. `source`
uses the same coarse labels as Overview, `revision` matches a literal
case-insensitive prefix and `since` is an inclusive start in Unix
microseconds. The coordinator's `GET /api/runs/meta` repeats the authorized
page query for display labels. Quick-filter totals ignore status and cursor.
They use complete pages or indexed projections with at most 256 additional
run summaries. Expensive totals are omitted. Rows render independently of
this request, and the dashboard coalesces updates from the existing stream.

When only the status changes, Runs keeps the previous results visible until
the new history stream supplies its first snapshot. The server still selects
the rows. Totals can stay visible while the metadata request is pending
because the other filters are unchanged. Changing projects or search criteria
discards the previous results.

The [pipeline catalog](../../web/src/pipelineHistory.ts) ranks recent launches
from the shared feed. For large catalogs it can read one additional history
window per catalog page before switching to batched per-pipeline lookups.
Duration and latest-status filters cover all matching definitions. The
recent-runs endpoint accepts up to 50 authorized keys per request.

SQLite [indexes catalog launches](../../internal/history/catalog_recent.go) by
project, pipeline, start time and run ID. The first open backfills existing
memberships in one savepoint. Triggers track membership, rejection and
completion, leaving ordinary event inserts alone. A lookup merges indexed
starts with starts read directly from journals for unresolved memberships.
It excludes children and diagnostics before taking 12 per pipeline, then
reads outcomes, waits and activity in the same snapshot. Deleting a
membership also deletes its index row. PostgreSQL uses the original joined
query with a lateral lookup for each key in a batch.

Run summaries keep the journal's `status` for lifecycle operations.
The [execution projection](../../internal/runs/execution.go) adds a display
`phase` and a bounded reason code. On the coordinator, each visible
page samples [worker activity](../../internal/scheduler/activity.go) in one
batch. Offers count as queued until a worker starts. An executing sibling
wins over queued work; with no executing siblings, prior execution
distinguishes a capacity wait from an initial queue. A new scheduler
session restores that fact from replay. Pipeline admission gates precede
worker placement. Durable waits carry the next wake reason in the
suspension event so list requests need no graph reads. Standalone
inspection uses journal and heartbeat evidence without a live scheduler.
The coordinator also merges the [recorder's](../../internal/runs/record.go)
in-memory observations into the selected trace. A step can therefore
show its actual start before the next heartbeat write. Only matching
invocation and attempt numbers can update a dispatched step.

`GET /api/runs` and `/api/events` accept `phase` for display filtering
or `status` for lifecycle filtering. Phase searches scan authorized
candidate pages until one extra match proves there is a next page.
Optional `executing` and `queued` counts describe steps. `phaseSince`
records the queue timestamp of the representative pending request.
[Run timing](../../internal/runs/timing.go) merges attempt intervals before
windowing the graph. `executionUs` covers the union of measured worker
execution, `queueUs` the remaining time with outstanding step requests.
Orchestration and durable waits are included in total elapsed time.
When `timingAt` is present the browser advances one live counter from
that sample. Insights instead sums attempt times to measure total work.

On a local i7-1165G7, `BenchmarkActivities` sampled two runs in
0.41–0.44 µs with either one or 100,000 pending requests (624 bytes,
two allocations). In four interleaved before/after samples, median
time to read 100 summaries from 1,000 SQLite runs went from 1.22 to
1.25 ms. A 200-step window on a 1,000-step run went from 3.77 to
3.98 ms including timing across the whole run. These figures describe
the benchmark fixtures, not a latency guarantee.

The [run workspace](../../web/src/RunView.tsx) shares one invocation ID across
Developer, Graph, Timeline, Steps and the **Step** tab in **Properties**.
The **Run** tab uses the same run snapshot. The workspace owns panel state
and uses the same content in the desktop sidebar and mobile sheet.
The URL pins an explicit selection. Otherwise the server's
[run-wide summary](../../internal/dashboard/detail.go) identifies an issue even
outside the current 200-invocation window.
Name searches can fetch an index without loading every preview.
The [graph](../../web/src/Graph.tsx) lays out nodes in topological order,
batching edges by type and highlighting the selected node's edges.

While a read is in flight, newer revisions queue one follow-up read.
Changing windows or losing access invalidates the old read. Developer
requests a [bounded tail](../../web/src/runOutput.ts) for the selected attempt
when authorized. It caches up to six tails by invocation and attempt,
checking the run's log cursor for freshness. Full logs and line links
switch to the journal, which supplies a cursor for incremental reads.
The workspace indexes line positions by invocation as writes arrive, so
switching steps only reads the selected step's lines. The [step console](../../web/src/StepConsole.tsx)
shows the result or execution details when a completed step has no logs.
The [log viewer](../../web/logs/LogViewer.tsx)
renders the visible rows with a small buffer on either side. Search and
export use the full set of matching lines in memory. Standalone
tree previews are JSON. Only the coordinator's authorized artifact index
supplies archive downloads; matching previews identify producers.

Cancellation signals an active writer through the activity row. For
waiting runs, cancellation competes directly with the next firing by
appending a terminal event and deleting the wake-up in one transaction.
The dashboard never executes pipeline code or resolves artifact paths.

## Observability and execution analytics

History establishes execution facts. Telemetry measures the running system,
resource accounting measures work, and Insights analyzes executions. None of
the three authorizes a step or decides whether to retry it.

**Operational measurements.** The coordinator owns one
[metrics instance](../../internal/telemetry/metrics.go). The
[history observer](../../cmd/nebula/observed_history.go) measures append latency
and errors around the existing write. It publishes execution counters and
application samples **after** success. Loading a committed prefix recovers
timing and placement context; it cannot increment the execution counters.
An unresolved authorization can stop replay before the first new event.
Count the recovery refusal separately from any committed attempt outcome.
Direct cancellation of a waiting run and pre-engine catalog failures report
only after their transactions commit. No exporter does network I/O in a
handler, under a scheduler lock or on the journal writer.

Duration histograms increment one fixed, disjoint atomic bucket. Snapshots
compute cumulative counts and sample the sum independently.
[`Scheduler.Stats`](../../internal/scheduler/stats.go) visits only registered
agents and configured queues. A heap tracks the oldest outstanding submission
batch, including restored queue times. Blocking reasons come from the last
scheduling pass, which can stop at a fleet-wide capacity gate. `Inspect`
remains the more expensive per-request explanation. Neither arbitrary IDs
nor user strings become labels on system metrics.

**Resource accounting.** A process attempt carries optional
[usage](../../internal/resource/usage.go) with its result, including in an agent's
spooled completion. Measure setup, process, artifact and cleanup wall time
separately. Read available cgroup v2 counters before deleting the group.
Fall back per counter to the child's wait result, never process-wide child
totals. The source distinguishes a measured zero from an unavailable value.
Linux process I/O counts storage blocks rather than bytes passed to `read`
or `write`; a live procfs sample covers the driver, not all descendants.
Usage data is advisory, excluded from replay decisions and command outputs.

One [sampler per agent](../../internal/cluster/usage.go) visits up to 32 live probes
per second in round-robin order. It reads outside the registry lock. A
remote sample uses an idle WebSocket writer and an existing opaque offer
token; the coordinator assigns the attempt identity and receipt time.
Samples expire after three heartbeat intervals. Completion and control
traffic have priority. Standalone commands collect final usage without polling.

**Insights.** [The CLI and dashboard](../../cmd/nebula/insights.go) share an
[analysis service](../../internal/insights/service.go). The background projector
uses a separate database connection and a bounded channel of completed run IDs.
A paged sweep repairs missed notifications and rebuilds missing projections.
It decodes public events outside the write transaction and inserts at most
one immutable `execution_stats` row per terminal run. The table and its
indexes are disposable; dropping the table while stopped and reopening
Insights rebuilds it. The CLI catches up before an overview. Analysis and
comparisons of individual runs read public history directly, without
recovery payloads or previews. A projection includes durations, counts and
resource totals, never application log messages or metric labels.

The [indexer](../../internal/insights/metrics.go) records cache decisions, retry
execution, queue-only wall time and critical-path membership while the
validated trace is in memory. A single call reuses its recorded queue total;
repeated calls retain individual measurements for percentiles. An optional
run-level field identifies projections that carry these measurements.
Reports omit incomplete totals for groups that include older projections.

The overview scans the indexed start-time window newest first. It retains
individual durations for exact nearest-rank percentiles, so memory scales
with matching samples. It returns at most 60 time buckets and 20 rows per
ranking. [Overview and Performance](../../internal/insights/explore.go) share a
dashboard report that qualifies each step by pipeline, retains 12 example
runs per group and returns up to 100 rows per ranking. A single scan includes
the optional preceding period, decoding only run totals for that interval.
The dashboard reuses this report across tabs, searches and sorting. The
[finding rules](../../internal/insights/findings.go) compare each pipeline's latest
ten decisions or successes. They keep representative run and invocation IDs
for drill-downs. Only the top 20 findings are returned. Pinning an interval
with a subset of runs requests a report scoped to that bucket. Run lists
can seek directly into the index without recomputing rankings.
[Revision comparisons](../../internal/insights/revisions.go) scan one pipeline
and window newest first, accumulating samples only for the two selected
revisions. Step inspectors request one invocation and a log tail limited to
128 recent batches, 512 writes and 16 KiB, under the usual log grant.

A step's attempt history includes its latest result: aggregate
either that history or the single result. CPU, storage I/O and worker time
add across attempts; peak memory is the maximum measured attempt peak.
The [critical path](../../internal/insights/path.go) follows settlement order with
distinct pipeline entry and exit paths. Joins, timers and signals carry dependencies
but have zero weight. A late sibling cannot extend an already-settled
pipeline's downstream path. Comparisons pair qualified names by occurrence
in first-demand order.

Coordinator gauges have a separate, lossy lifetime. Every five seconds
[one transaction](../../internal/history/samples.go) adds each gauge and its sample
count to four resolutions and expires old buckets. Queries divide sums by
counts so sparse periods are not overweighted. Retention is six hours at
five seconds, seven days at one minute, 90 days at one hour and a year at
one day. The dashboard reads a single resolution per window and coalesces
points for plotting. It uses the returned grouping interval to identify
gaps without interpolating across missing readings. Coordinator recovery
counters are cumulative since startup, independent of the selected history.
Reservations are distinct from measured consumption.
The run list and projection sweep poll `data_version` on the analytics
connection. Its own writes cannot trigger a new sweep or full run-list refresh.

**Live forecasts.** The [observer](../../internal/forecast/observe.go) reads an
authorized inspection before windowing. It can inspect up to four directly
awaited children under their own grants. It never schedules work, adjusts a
deadline or writes a decision to history. An analytics error can remove a
prediction without failing the inspection. Durations and Unix timestamps
are microseconds; zero remaining time means unknown.

The [profile cache](../../internal/forecast/profiles.go) shares one cold scan per
project/pipeline, including the empty standalone project. Each of 32 entries
expires after 15 seconds. Keep at most 64 recent Insights projections, 512
qualified step names and 64 timings per series. Separate children by their
actual root, since their catalog identity belongs to the parent. Standalone
`inspect` can index up to eight missing successes among the 64 newest
starts in a short, best-effort pass. Execution never waits for indexing.

Use passed runs, excluding signal waits and cache hits from wall times.
Prefer matching revisions and comparable step placements. Sample at most
four repeated calls per run; count independent runs for confidence. A
point estimate is the median residual among at least three surviving runs.
The [historical check](../../internal/forecast/profile_review.go) walks forward
without using overlapping runs. It reports coverage and median absolute
error. Suggest P95 plus a quarter only after five comparable successes,
all without durable suspension.

The [live calculation](../../internal/forecast/live.go) memoizes exits through
data, control and nested pipeline edges. Parallel paths join by maximum.
For a unique running step, measured wall time from its start to run end
already includes subsequent work, even if the VM hasn't declared it yet.
Compare that estimate with the known path rather than adding them. Model
throughput changes on the critical path, retry delays and timer deadlines.
An unresolved child or external signal suppresses the run finish. Check
running attempts against the current turn deadline; compare a whole-run
estimate only with single-turn history and no known suspension ahead.

[Capacity forecasts](../../internal/forecast/capacity.go) advance a
[detached scheduler](../../internal/scheduler/projection.go) to estimated
releases. Copy mutable state while locked; read measurements and profiles
and run the driver after unlocking. No arrivals, preemptions or future
locality updates are assumed. Untimed work keeps its reservations and
prevents a complete drain estimate for its queue. Bound placement to 128
active and waiting tickets, 64 workers, 2,048 waiting-ticket/worker pairs,
six profile lookups, a 30-day horizon and a 40 ms query budget. Drop
oversized projections rather than scheduling a truncated queue.

**Progress.** `progress()` is a synchronous, public measurement scoped to
the current pipeline. A live VM turn publishes only its last report per
pipeline. These reports are separate from journaled application observations:
they create no tasks, events, recovery decisions or replay comparisons.
The [recorder](../../internal/runs/record.go) coalesces them into existing activity
heartbeats. Physical measurements belong to a specific attempt. A Unix
host command can supply them over an opt-in pipe, independent of captured
streams. Remote agents reuse the bounded sampler and offer token; coordinator
receipt time anchors the rate. Ignore late measurements, and clear the live
overlay on settlement, suspension, interruption or termination.

**Application observations.** The optional
[TypeScript module](../../internal/orchestration/telemetry.ts) leaves existing
bundle fingerprints intact. A lazy handle delivers once per execution
through a per-VM hook or simulator sink. The bridge enforces byte, record
and series limits. Observations belong to the owning orchestration turn
and inherit its timestamp. Replay compares the ordered records, including
canonical JSON fields. They consume no worker slots and create no graph
nodes. These are explicit public journal data even when previews are off.
Process logs use the separate bounded recorder described above.

**Export.** Prometheus and OTLP use the same
[metric families](../../internal/telemetry/visit.go). Application export requires
an additional opt-in and has its own 256-series cap per coordinator. The
[OTLP/HTTP JSON writer](../../internal/telemetry/export/otlp/export.go) queues up
to 2,048 completed spans, batches up to 256 and bounds requests to three
seconds. It drops on overload or delivery failure, with no durable outbox.
External logs contain lifecycle metadata only. Stable trace IDs derive from
run identity and start time. A new active segment after a durable sleep
shares that trace ID without keeping a span alive during the wait. Attempt
IDs include the invocation and physical attempt number. W3C links correlate
incoming requests, source receipts, deliveries and runs; command environment
propagation is separately opt-in. See the
[operator guide](../operations/observability.md) for privacy,
thresholds, limits and flags.
