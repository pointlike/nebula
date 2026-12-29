# Milestone 26: scale, performance and efficiency

The largest improvements were in queries that used to visit most of a
history to produce one page, and in the wait for a high-priority grant
behind a blocked batch. Whole-build throughput is a separate measurement.
See the [workload definitions](README.md#compare-builds) and
[implementation notes](../ARCHITECTURE.md#milestone-26-scale-performance-and-efficiency).

## Reproduce the comparison

The baseline is `acb4bba84a58a5a923b856c272ee3bb465aa7df5`. The candidate
includes all Milestone 26 changes together. Measurements used an Intel
Core i7-1165G7, Linux amd64, Go `1.27.4-X:nodwarf5` and `GOMAXPROCS=2`.
The SQLite journal uses WAL and `synchronous=FULL`. The main trials used
tmpfs to focus on compute and allocation. The disk trials used local
NVMe/ext4. Use a fresh scratch directory on the filesystem of interest.

```sh
npm run build:dashboard
export GOMAXPROCS=2
npm run -s bench -- --compare acb4bba --samples 5 --iterations 3 --json > local.json
npm run -s bench -- --profile large --only events,mixed,scheduler,writes,fleet,logs \
  --compare acb4bba --samples 5 --iterations 3 --json > large.json
npm run -s bench -- --only engine,scheduler,logs --compare acb4bba \
  --samples 7 --iterations 30 --json > short.json
npm run -s bench -- --only dashboard,logs,catalog,history --samples 20 --json > tail.json
# Set TMPDIR to a local disk directory for this comparison.
npm run -s bench -- --only writes,mixed --compare acb4bba --samples 5 --iterations 3 --json > disk.json
```

The runner alternated which build ran first. Unless specified, tables use
the median of five process results with three operations per case in each
process. Times are per operation. MB and kB are decimal. `B/op` is cumulative
heap allocation during the timed work. A lower value need not translate to
a lower peak resident set. The host was shared and clock speeds varied.
Repeat small timing differences on the target machine before acting on them.

## Which operations changed?

| Workload, tmpfs | Before | After | What was timed |
|---|---:|---:|---|
| Go replay, 1,000 sequential commands | 0.935 ms | 0.696 ms | Completed in-memory journal |
| Go replay, 1,000 commands in one turn | 0.478 ms | 0.417 ms | Same command count, different width |
| TypeScript `Parallel`, 1,000 live steps | 31.6 ms | 30.5 ms | In-memory execution |
| TypeScript `Map64`, 1,000 replayed steps | 42.7 ms | 41.6 ms | VM reconstruction and replay |
| Priority grant with 1,000 requests waiting | 35.4 µs | 0.89 µs | Worker release through `Take` |
| Priority grant with 10,000 waiting | 371 µs | 2.94 µs | Worker release through `Take` |
| Entire 10,000-request case | 5.25 ms | 4.92 ms | Submit, grant, backfill and drain |
| First 50 passing runs | 91.6 ms | 1.25 ms | 10,000 passes and one older failure |
| Find the old failure | 40.0 ms | 15.4 ms | Same history, sparse match |
| Find active runs | 42.5 ms | 14.7 ms | Same history, no match |
| Unfiltered deep page | 1.49 ms | 1.49 ms | 1,000 runs with tied timestamps |
| Recent launches, 50 busy pipelines | 344 ms | 10.2 ms | Up to 12 starts per pipeline |
| Recent launches, one pipeline with 50,000 runs | 201 ms | 0.29 ms | Same 150,000-launch database |
| All-time statistics, one busy pipeline | 395 ms | 283 ms | Includes exact duration median |
| Last 200 of 1,000 steps, batched previews | 9.90 ms | 7.09 ms | HTTP detail handler, 1 KiB inputs and outputs |
| Compare two 1,000-run periods | 11.3 ms | 10.8 ms | Insights HTTP handler |
| First event frame for eight subscribers | 5.59 ms | 1.73 ms | Concurrent burst with a fresh journal revision |

### Execution and scheduling

The [replay fixture](../internal/engine/replay_bench_test.go) checks the
recorded outputs with handlers removed. Reserving trace storage and reducing
digest allocations cut sequential replay from 1.54 MB to 554 kB per operation.
The one-turn case went from 621 to 556 kB. The TypeScript `Map64` replay
includes VM and promise work. Its allocation fell from 37.2 MB to 36.2 MB.
`Parallel` and `Map64` retain their different failure and demand semantics.

The small 64-step live case in memory was slower. At seven pairs of
30 operations the medians were 42.9 and 45.9 µs. With the native benchmark
pinned to two cores (`taskset -c 1,2`), seven alternating pairs gave
33.0 and 35.0 µs at 3,000 operations and 31.9 and 32.3 µs at 10,000.
Process means spanned 31–54 µs in the last trial. The corresponding SQLite
case at 30 operations took 1.06 ms on both builds.

The [priority case](../internal/scheduler/priority_bench_test.go) has two busy
agents. When the smaller one becomes free, a high-priority request competes
with a runnable ticket behind alternating large requests. The short grant
improves because an outranked run can be skipped before aging or protection
applies. The test checks the next backfill and every subsequent grant. It
doesn't predict the speedup for a FIFO backlog or a saturated worker.

### History and inspection

- The SQLite catalog fixture grew from 35.76 to 47.79 MB, about 80 extra
  bytes per launch with these short IDs. Seeding rose from 3.07 to 4.73 s,
  including `ANALYZE`. This synthetic bulk insert exercises the new triggers.
  Existing stores pay for a one-time backfill on first open. Allow disk and
  write time proportional to the number of catalog memberships. Queries still
  examine unresolved memberships, and computing exact lifetime statistics
  still visits the population. PostgreSQL retains its joined catalog query.
- Common status filters can stop as soon as the page is full. A rare search
  may still traverse the whole time range. Missing terminal index entries
  are resolved from journals. The standalone failure in this fixture has
  no index entry.
- Batched preview allocation fell from 9.52 to 5.22 MB for the final page.
  A single very wide delivery can still require decoding most values. The
  first 200 steps of the one-turn trace took 4.12 and 4.20 ms. Bounding
  the page doesn't bound full graph validation.
- For two periods with 20 calls per run, the standalone Insights scan
  allocated 4.03 and 2.41 MB. Its test cursor mirrors each revision's
  decoder. The SQLite HTTP test fell from 3.46 to 2.39 MB and returned the
  same response size. Exact queue and duration percentiles still require
  space proportional to measured calls.

### Process costs

Median Linux counters for entire local suites. They include fixture setup,
validation, teardown and all cases in the suite. CPU is user plus system
time. RSS is each fresh process's high-water mark.

| Suite | CPU seconds before → after | Peak MiB before → after |
|---|---:|---:|
| Orchestration | 0.806 → 0.787 | 63.7 → 63.6 |
| History | 0.767 → 0.400 | 31.4 → 29.8 |
| Catalog | 5.93 → 5.66 | 32.9 → 33.3 |
| Dashboard | 0.278 → 0.258 | 41.7 → 40.2 |
| Event subscribers | 0.044 → 0.021 | 28.9 → 30.4 |
| Mixed | 0.611 → 0.603 | 48.4 → 48.8 |

## Storage and mixed workloads

The burst test completes 100 independent one-step runs through one writer.
The [mixed workload](mixed_test.go) instead runs 20 TypeScript builds
through a shared permit and a four-slot scheduler. One additional watched
build stays active while clients read history, detail and logs. A round
checks all 105 grants, every output, persisted logs, permit release and the
absence of leftover reservations. Handler timings include client decoding
and exclude transport, rendering and browser scheduling.

| Workload | Before, runs/s | After, runs/s | Run p95 before → after |
|---|---:|---:|---:|
| 100-run burst, tmpfs | 2,250 | 2,264 | 44.5 → 44.6 ms |
| 100-run burst, NVMe | 2,380 | 2,567 | 43.9 → 40.5 ms |
| Mixed, tmpfs, no clients | 527 | 550 | 39.4 → 37.0 ms |
| Mixed, tmpfs, 8 clients | 455 | 451 | 44.3 → 44.8 ms |
| Mixed, NVMe, no clients | 154 | 150 | 132 → 133 ms |
| Mixed, NVMe, 8 clients | 161 | 148 | 124 → 138 ms |

The disk sample with eight clients lost about 8% throughput. A longer
repeat (`--only mixed --samples 7 --iterations 5` on disk) lost about 3%,
from 144 to 140 runs/s. The main tmpfs trial was close to flat. No general
improvement in build throughput is established. The eight-client tmpfs
p95 for reads rose from 12.6 to 14.6 ms. These clients make independent
HTTP requests. The shared event page helps simultaneous subscriptions,
a different access pattern.

For disk runs, the median Linux output-block counters for the whole
writes suite were 8,640 and 8,760. For the mixed suite they were 62,048
and 62,976. Both recorded zero input blocks. The kernel can serve reads
from cache. These counts include setup and cleanup, and cannot be used to
infer physical device throughput or crash durability.

## Selected large workloads

The six selected large suites ran sequentially on tmpfs with five pairs of
three operations. The fleet inventory case uses authenticated agents in
one process with real WebSocket connections. The distributed round trip
uses a separate 100-agent fixture with durable receipt checks.

| Workload | Before | After |
|---|---:|---:|
| High-priority grant behind 100,000 requests | 3.74 ms | 5.01 µs |
| Submit and drain the same batch | 45.5 ms | 43.2 ms |
| Uncontended fan-out, 100,000 requests | 41.9 ms | 41.4 ms |
| 1,000 concurrent SQLite runs, p95 per run | 282 ms | 282 ms |
| Snapshot 1,000 connected agents | 0.855 ms | 0.783 ms |
| Durable round trip, 100 agents | 21.6 ms | 16.6 ms |
| Read last 100 of 1,000,000 log lines | 0.313 ms | 0.331 ms |
| First frame for 50 subscribers | 28.8 ms | 4.27 ms |
| 20 builds with 50 clients, 150 reads | 64.9 ms | 66.7 ms |

The 50 subscribers made 50 journal page reads before and one after. Process
CPU dropped from 173 to 36 ms. With 50 independent clients in the mixed
trial, median throughput was 395 and 402 runs/s. The median of the process
p95s for history, detail and logs was 57.8, 43.3 and 11.3 ms after the
change. The last build can finish before the last read. A shorter three-pair
trial gave 369 and 294 runs/s with the same client count, so treat these
bursts as contention checks. Loopback timings varied too: baseline process
means for the 100-agent case ranged from 16.5 to 30.5 ms.

## Responsiveness checks

These are local calibration targets for interactive reads. Each p95 below
is the 19th of 20 sorted single-operation measurements, each in a fresh
candidate process. History and catalog measure store calls. The other
cases include in-process HTTP handlers and JSON encoding.

| Read | Target | Observed p95 |
|---|---:|---:|
| History, find the old failure in 10,001 runs | 100 ms | 18.2 ms |
| Catalog, recent launches across 50 busy pipelines | 150 ms | 11.2 ms |
| Detail, final 200 steps with batched previews | 200 ms | 9.29 ms |
| Log tail, 100 of 10,000 lines | 50 ms | 0.72 ms |
| Insights, 1,000 runs plus previous period | 500 ms | 12.0 ms |

The separate all-time statistics query for 50,000 runs took **300 ms p95**,
above the interactive catalog target. A deployment should also measure
browser rendering, the network, representative grant sets, backend storage,
and competing writers. The large 100,000-step VM, million-entry history and
suspension, and 100,000-file artifact cases remain opt-in. The local run
verified a 1,000-file tree and resumed a signal in a 1,000-wait population.

## Correctness and regression checks

The Go test suite and vet passed, with PostgreSQL 16 available for integration
tests. The full race suite passed during integration. After the final journal
write change, the history, cluster, scheduler, dashboard, run service and
runner race suites passed again, together with CLI recovery and replay
checks. A four-second [stability trial](stability.md) under the race detector
completed seven cycles, 14 resumes and 77 grants. The 50-subscriber and
50-client mixed benchmarks also passed under the race detector. The embedded
dashboard built, and all 244 web and 177 SDK tests passed.

Use the [regression check](README.md#reading-results-and-checking-regressions)
on a stable host with a trusted baseline. An isolated fixture that increased
from 100 to 125 ns/op passed a 25% threshold and failed a 20% threshold.
The failed check still produced valid JSON. The runner also rejected an
unknown revision, invalid selectors and mismatched workloads.
