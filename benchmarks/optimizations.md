# Nebula 13B: measured optimizations

The biggest throughput gains were under contention. One writer completing
1,000 simultaneous durable runs went from **76 to 1,395 runs/s**. The
scheduler went from **8,471 to 346,200 grants/s** with 1,000 competing
sessions. Neither number predicts the speedup of a single build.

## How the comparison was made

The control was a source snapshot taken immediately after [13A](baseline.md).
Separate Go test binaries ran against the same fixtures, alternating which
version ran first. Linux amd64, Intel Core i7-1165G7, `GOMAXPROCS=4`,
Go `1.27.4-X:nodwarf5`, local NVMe/ext4, SQLite WAL with `synchronous=FULL`.
The tmpfs controls use the same SQLite settings but provide no crash durability.
See the [workloads and commands](README.md) for reproduction.

Unless noted, numbers are medians of three trials. Scheduler trials used
300 ms per case, small in-memory TypeScript live trials used five samples of
600 ms, and large workloads used one operation per sample. Allocated bytes
are cumulative Go heap allocations; peak RSS is Linux `wait4` for a fresh
process, including setup. Changes are ratios of medians on this host. Shared
host load, GC and storage sync times varied. These are measurements of the
combined implementation, not isolated attribution to each patch.

## Durable writes

The [journal](../internal/history/group.go) and [lease ledger](../internal/cluster/ledger.go)
each have their own [writer](../internal/groupcommit/writer.go). Uncontended
calls take the single-write path. A waiting caller can take the writer and
drain other ready callers, without a timer or background worker. Caps are
64 journal requests or 128 leases, with a soft 1 MiB budget. One event is
never split. Each journal request keeps its sequence fence, checkpoint,
preview and wake-up changes together under a savepoint. Lease conflicts
fall back to individual writes only after a confirmed rollback. A failed
commit fails the group; nobody sees success before commit.

| Concurrent one-step runs | Before, runs/s | After, runs/s | Before p99 | After p99 |
|---:|---:|---:|---:|---:|
| 100 | 75 | 1,285 | 1.33 s | 77.8 ms |
| 1,000 | 76 | 1,395 | 13.13 s | 716 ms |

These are saturation bursts with a non-cancelable context. On tmpfs the
100-run case went from 2,729 to 3,389 runs/s. In a separate system call trace
of 100 runs, WAL syncs including setup fell from 421 to 31. At 1,000 runs
the group path used 13.6 MB vs 11.7 MB of allocations (+16%). A caller can
cancel before handoff; once claimed it waits for the transaction outcome.
Slow commits and transaction-wide failures can therefore affect neighbors.

As an independent check, 1,000 cancelable runs shared a writer using the
engine's usual five-second commit grace. A second connection read each
dispatch from inside the handler and each completion from inside the
continuation. All 1,000 finished. After closing and reopening both stores,
replaying all 1,000 produced the original outputs with zero additional effects.

For **one Go run** on disk, one step took 14.16 → 13.88 ms, and 64 steps
took 15.56 → 15.97 ms (five 400 ms samples). The ranges overlap. The
uncontended one-step burst on tmpfs used the same 170 allocations on both
versions. One sequential run has no other writer to batch with.

### Remote loopback

Real authenticated WebSockets, one tiny step per agent, five samples of
three runs each. This also includes scheduling and durable engine results.

| Agents | Before | After | Before → after, tmpfs |
|---:|---:|---:|---:|
| 1 | 27.6 ms | 29.8 ms | 1.04 → 1.08 ms |
| 10 | 100 ms | 70.1 ms | 4.33 → 2.76 ms |
| 100 | 745 ms | 99.7 ms | 17.5 → 7.70 ms |

The tmpfs controls used three samples of five runs. At 100 agents,
throughput rose from 134 to 1,003 receipts/s and allocations rose 6.8%.
A separate trace counted 164 → 72 WAL syncs; the receipt files still have
their own durability cost. The single-agent case cannot batch lease writes.
Its disk timings were noisy: a follow-up with 15 runs per sample reversed
the direction (34.4 → 29.1 ms, five samples). No reliable one-agent gain.

## History and dashboard

The [history query](../internal/history/queries.go) merges indexed run
starts and launch failures by `(started, run)` before joining summaries.
No second authoritative summary or recovery state is required. The index
is built on first open, including existing history. On a copied population
of one million completed runs the logical database grew from 1,116 to
1,147 MB (+2.8%). In one paired trial the full `List` went from 12.94 to
10.46 s and 1.22 to 1.03 GB allocated. The dashboard now asks for a page
instead. The full-list numbers are **not** per-page speedups.

| Population | First 100 | 100 halfway through history |
|---:|---:|---:|
| 1,000 | 1.71 ms | 2.36 ms |
| 10,000 | 1.95 ms | 1.94 ms |
| 1,000,000 | 1.16 ms | 1.32 ms |

These are averages of ten reads per case, excluding seeding. Every start
time ties, so seeking only by timestamp would not suffice. The million-run
pages allocated 31 and 32 kB respectively. The point is that neither page
showed growth proportional to the population.

The [live feed](../internal/dashboard/server.go) sends 50 runs by default
and optionally watches a selected off-page run. A new connection, a changed
window or a catalog revision gets a snapshot. With `delta=1`, stable windows
receive only changed rows. `GET /api/runs` uses the same cursor (`before`
in Unix microseconds plus `beforeID`). A heartbeat can expire without a
database write, including while filtering for interrupted runs.

The graph and timeline fetch 200 invocations and their public previews at
a time. `/api/run` without a limit still returns the complete detail. The
inspector can jump to an off-page dependency or a step blocking recovery.
Run totals and resume eligibility are computed over the full trace.

| 100,000-step HTTP detail | Time | JSON | Allocated |
|---|---:|---:|---:|
| Before, full | 499 ms | 38.54 MB | 584 MB |
| After, full | 487 ms | 38.52 MB | 581 MB |
| After, first 200 | 260 ms | 75.2 kB | 262 MB |

This cuts the initial response by **99.8%**, but only halves server time.
The benchmark includes encoding and the response buffer, excluding network
and browser rendering.

Tradeoffs:

- Up to two lazy read-only connections keep long UI scans off the execution
  writer. A read snapshot can delay WAL checkpointing. Rare substring or
  status filters may still scan the remaining history. Pipeline overviews
  compute an exact scoped median, and latest-run lookup issues one scoped
  query per pipeline missing from the first page. Off-page pending totals
  can lag by the 15-second refresh interval.
- A graph window bounds visible node count, not the size of one node or its
  dependency list. The server still reconstructs and validates the whole
  trace, and a wide batch of previews can span windows. The log label list
  and artifact discovery can also cover the entire run, on demand.
  Graph edges are drawn within a page; cross-page dependencies remain links.

## TypeScript

The [resolver](../internal/orchestration/sdk.ts) reuses one settled promise
and hoists the ordinary step callback to declaration time. The extra `await`
boundaries preserve the scheduling and adoption order, including immediate
serialization failures. Changing the resolver can change compiled bundle
digests. The measured 13B build also shipped the previous resolver for
replay. The subsequent single-SDK cleanup is outside these measurements
and line counts.

| Shape | Steps | Live | Allocated per step, live | Replay |
|---|---:|---:|---:|---:|
| Sequential | 100 | 6.56 → 5.95 ms | 47.0 → 39.9 kB | 6.72 → 6.05 ms |
| `all` | 1,000 | 49.6 → 44.4 ms | 39.8 → 32.0 kB | 51.6 → 44.8 ms |
| `map`, 8 | 1,000 | 68.9 → 61.9 ms | 47.1 → 39.2 kB | 61.3 → 55.9 ms |
| `map`, 64 | 1,000 | 67.4 → 62.2 ms | 47.2 → 39.4 kB | 65.4 → 57.7 ms |

Replay used 300 ms samples and checked zero handler calls and zero appends.
At **100,000 live steps** in memory, `all` went from 5.33 to 4.43 s,
4.07 to 3.28 GB allocated and 2,784 to 2,425 MiB peak RSS. `Map64` went
from 5.15 to 4.30 s and 4.79 to 4.01 GB allocated, but peak RSS **rose**
from 177 to 182 MiB. Bounded demand is still the much smaller working set.
`all` collects failures and `map` stops on failure; no automatic substitution
was made. On disk, single-run `Map8` and `Map64` at 1,000 steps changed
little (1.74 → 1.70 s and 261 → 259 ms); commit latency still dominates.

## Scheduler

| Workload | Before, grants/s | After, grants/s |
|---|---:|---:|
| 10 competing sessions | 264,600 | 608,200 |
| 100 competing sessions | 59,510 | 521,900 |
| 1,000 competing sessions | 8,471 | 346,200 |
| 100 heterogeneous agents | 193,300 | 1,006,000 |
| 100,000 requests, no permits | 1,964,000 | 2,493,000 |
| 100,000 requests, one permit | 1,299,000 | 1,440,000 |

Each queue [indexes](../internal/scheduler/heads.go) equivalent waiting
heads by service order. A placeable head can win without examining the
rest when age cannot change the order. Active, blocked, differently
constrained or aged work can still require linear scans. A sorted fleet
allows early exit on an unbeatable placement and a pinned workspace
checks its own agent directly. This costs two session fields, a pointer
per waiting session, and slice movement on agent changes. Ordinary fan-out
allocations stayed effectively flat. These are grants, not executions.

## Artifacts and compilation

[Extraction](../internal/artifact/store.go) tries an exclusive rooted open
first and creates missing parents on demand. It now reuses the destination
writer wrapper as well as the copy buffer. A trace of 1,000 files went from
1,000 redundant `mkdirat` calls returning `EEXIST` to zero. A file whose
parent was omitted from the archive can now need a second open.

For 100,000 files of 1 KiB each, allocation fell from 98.5 to 72.8 MB
(−26%) and from 2.52 to 2.02 million allocations. On tmpfs, median
materialization went from 3.76 to 3.18 s. Disk times varied substantially:
one set of three pairs showed 4.45 → 4.36 s, another 2.16 → 2.96 s.
The second set was **37% slower**. To remove variation in fixture setup,
a follow-up alternated the two extraction functions in one process against
the same archive, checking its digest each time. In six pairs the new path
won five times (median 2.61 → 2.32 s). The allocation and syscall reductions
were repeatable; do not assume faster wall-clock extraction on disk.

The large kernel-style fixture (1,442 clean and 120 incremental C
compilations, GCC 16.2.1, GNU Make 4.4.1) took 11.71 → 11.38 s. The
ranges overlap. Time outside Nebula's own Make processes went from 257
to 245 ms. The build remains dominated by Make and the compiler.

## Change size and checks

Physical line changes from `git diff --no-index --numstat` against the
pre-13B snapshot, including comments and whitespace. Shared writer code is
counted once. In `history/sqlite.go` the append path and its writer wiring
count toward journal batching; the schema hook and reader wiring count
toward history. Generated web assets, documentation and benchmarks are
excluded from production and test totals.

| Area | Production +/− | Net | Tests +/− | Net |
|---|---:|---:|---:|---:|
| Shared group writer | +72/−0 | 72 | — | 0 |
| Journal batching | +84/−7 | 77 | +148/−0 | 148 |
| Lease batching | +88/−3 | 85 | +136/−0 | 136 |
| History queries, readers and preview windows | +263/−48 | 215 | +170/−0 | 170 |
| Dashboard feed, navigation and detail windows | +412/−92 | 320 | +142/−0 | 142 |
| Catalog and Insights integration | +143/−43 | 100 | +66/−0 | 66 |
| SDK resolver and historical compatibility | +36/−5 | 31 | +55/−5 | 50 |
| Scheduler | +149/−17 | 132 | +87/−0 | 87 |
| Artifact extraction | +13/−5 | 8 | +59/−0 | 59 |
| **Total** | **+1,260/−220** | **1,040** | **+863/−5** | **858** |

Benchmarks added 41 lines and removed 11, net 30 lines. The generated
dashboard grew from 359,300 to 364,591 bytes (+5,291 bytes uncompressed).

The two adapters' tests exercise
the shared writer, including queued cancellation, version conflicts,
rollback and deferred commit failure. Other 13B checks covered pinned
bundles and replay, scheduler aging and backfill, rooted extraction, tied timestamps,
live deltas, reconnects and off-page recovery decisions.

Validation included `go test -p 2 -race -count=1 -timeout 60s ./...`,
`go vet -p 2 ./...`, 47 race-instrumented benchmark cases, `npm test`
(87 tests and type checks) and `npm run build --prefix web`. Chromium
checks at 1,440 and 390 px exercised history paging, search, a deep link,
graph and timeline windows, outputs, artifacts and log labels. A separate
coordinator fixture checked scoped history, full totals, off-page launch
failures, status filters and Insights.
