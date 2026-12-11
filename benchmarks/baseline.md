# Nebula 13A performance baseline

The largest costs here are repeated durable commits, unbounded history
reads and keeping a very wide TypeScript graph live at once. For the C
build, most of the time was already in Make and its child processes.

## What to try first

1. **Batch independent durable writes.** Start with a bounded group commit
   for concurrent runs sharing the [SQLite writer](../internal/history/sqlite.go).
   Drain already queued work, without adding a fixed delay to an idle writer.
   Keep each run's version checks, isolate conflicts, and release effects,
   result delivery and acknowledgments only after commit. Measure the burst
   tail as well as single-run latency. Cross-run batching alone cannot help
   a single sequential run. For wide runs, test larger bounded demand
   windows and batched remote [lease inserts](../internal/cluster/ledger.go).
   Preserve delivery order and never wait for the slowest sibling.
2. **Bound reads as history grows.** Add a rebuildable, indexed run summary
   ordered by `(started, run)` and cursor pagination. The [live feed](../internal/dashboard/server.go)
   currently refreshes the [whole list](../internal/history/queries.go) on
   changes. Send changes for the visible window and fetch trace sections
   and previews on demand. Check that the first page stays cheap as history
   grows and that a reconnect cannot lose changes.
3. **Keep demand bounded and reduce Promise churn.** Use the existing
   `map` for large independent inputs where its error behavior fits. Profile
   a plain-input path in the [SDK](../internal/orchestration/sdk.ts) with
   fewer intermediate promises. Check peak RSS **and** bytes allocated per
   step, including replay. Retain native `await`, shared lazy task identity,
   parent tracking and the recorded delivery order. `all` collects failures;
   substituting `map` automatically would change semantics.
4. **Reduce scheduler scans under contention.** Track runnable queue heads
   instead of walking every session in [pick](../internal/scheduler/select.go).
   Then measure prefiltering [eligible agents](../internal/scheduler/placement.go)
   by stable capability. Validate weighted fairness, aging, backfill, permits,
   workspace affinity and deterministic tie-breaking against today's scheduler.
5. **Cut per-file work in large workspaces.** First try reusing the last
   successfully created parent in [extraction](../internal/artifact/store.go)
   while keeping rooted opens, exclusive creation and digest verification.
   Measure whole-tree extraction again. Keep compilation scheduling inside
   Make; this fixture gives little reason to move every C file into a step.

These are proposals. The following measurements are of the existing engine.

## How to read the numbers

2026-12-16, Linux amd64, Intel Core i7-1165G7, `GOMAXPROCS=4`,
Go `1.27.4-X:nodwarf5`, GCC 16.2.1, GNU Make 4.4.1. Temporary storage was
local NVMe/ext4 unless marked tmpfs. SQLite used WAL and `synchronous=FULL`.
The tmpfs controls change the filesystem for the whole fixture; they do not
provide crash durability or isolate the cost of a single syscall.

See [commands and timing boundaries](README.md). Numbers are medians of
three samples unless marked single trial. Use `-benchtime=1x -count=3`
for end-to-end trials, `3x` per sample for loopback and `300ms` for scheduler,
compiler and startup measurements. Kernel trials alternated order; large
in-memory TypeScript trials
rotated order, using a fresh test process per case. Process CPU (user +
system) and peak RSS came from Linux `wait4`, including setup. Allocation
figures are cumulative Go heap bytes per operation. Profiles and syscall
traces were collected separately. Host load, disk sync latency and completion
batch sizes vary; these are starting points for paired comparisons, not limits.

## Kernel-style compilation

Both configurations together, including one header edit and rebuild each:

| C compilations, clean + incremental | Native Make | Nebula | Outside Make in Nebula | Of which snapshots |
|---|---:|---:|---:|---:|
| 482 + 40 | 3.50 s | 3.77 s | 175 ms | 42 ms |
| 1,442 + 120 | 10.11 s | 10.41 s | 244 ms | 62 ms |

On the larger case the clean Make phases took 9.23 s native and 9.29 s
inside Nebula. Incremental phases took 883 and 858 ms respectively. The
Nebula total ranged from 10.25 to 10.74 s, overlapping the native range of
9.90 to 10.64 s. The **244 ms** comes from subtracting Nebula's own six
process times, not from subtracting independent medians. That includes
TypeScript compilation, orchestration, SQLite, snapshots, workspace setup
and cleanup. This measures a generated userspace C fixture, not Linux build time.

## TypeScript and replay

Compiling the TypeScript benchmark took 4.12 ms. Running a compiled program
on an empty input, including a fresh VM and SDK initialization, took 0.246 ms.

The following cases ran 100,000 increments with eight engine workers in
memory. Replay times are single trials from completed journals. Every replay
checked ordered results, zero handler executions and zero new appends.

| Demand | Live | Live process CPU | Peak RSS, live | Allocated, live | Replay |
|---|---:|---:|---:|---:|---:|
| `all` | 5.18 s | 10.20 s | 3,099 MiB | 4.06 GB | 4.59 s |
| `map`, 8 | 3.77 s | 5.88 s | 184 MiB | 4.78 GB | 4.45 s |
| `map`, 64 | 3.79 s | 5.99 s | 177 MiB | 4.80 GB | 4.55 s |

`map` bounded the live task graph but allocated **more** bytes in total.
Both shapes retain inputs, outputs and the trace. In a separate 1,000-step
`Map8` profile, about 44% of allocated bytes were under Sobek's
`Promise.createResolvingFunctions` and 32.5% of CPU samples under background
GC marking. A 10,000-step sequential run took 495 ms live and 420 ms on
replay (single trial).

### SQLite live runs

| Demand | Steps | Journal appends on ext4 | ext4 | tmpfs |
|---|---:|---:|---:|---:|
| Sequential | 100 | 202 | 682 ms | 39.8 ms |
| `all` | 1,000 | 4–5 | 72.9 ms | 61.2 ms |
| `map`, 8 | 1,000 | 497–499 | 1,764 ms | 114 ms |
| `map`, 64 | 1,000 | 53–65 | 319 ms | 63.0 ms |

The window controls outstanding demand, not the number of workers. With
these tiny handlers a wider window gave the engine more results to commit
together. The [worker pool](../internal/engine/workers.go) drains what is
ready when the owner wakes. Real I/O and external service limits can
change the tradeoff. In separate `strace` runs, one and 50 single-step Go
runs made 29 and 225 sync calls including setup, consistent with four
additional syncs per run.

At **100,000 steps on ext4**, `all` took 5.69 s with 6 appends and `Map64`
took 27.40 s with 6,221 appends. Completed SQLite replay took 3.76 and
3.67 s, respectively. Peak RSS across live, seeding and replay was
3,392 versus 286 MiB (one process per shape, single trials). A smaller
working set is valuable, but these results rule out treating a narrow
window as a universal throughput optimization.

## History and dashboard

Single trials on different million-run populations seeded from one real
journal each, with shared timestamps and payloads:

| Population | Logical DB size | Operations |
|---|---:|---|
| Completed | 1.12 GB | List all 12.33 s, inspect one 0.21 ms |
| Suspended | 1.54 GB | Peek next wake 0.14 ms, load one 0.18 ms, signal through recovery 38.1 ms |

The list allocated 1.22 GB **before** HTTP encoding. The indexed wake
lookup was cheap even at this size. In a separate burst of 1,000 one-step
runs, one shared writer finished 71.5 runs/s, with p50/p95/p99 of
10.73/13.75/13.93 s from simultaneous release. Logical growth was
1,167 bytes/run. This single burst deliberately lets the writer drain;
it does not test client timeouts.

For one 100,000-step run, `/api/run` took 487 ms to produce 38.5 MB
of JSON, allocating 584 MB including the response buffer. In a separate
1,000-step profile, 55% of CPU samples were under `InspectEvents`. Reading
100,000 log lines took 156 ms; reading the last 100 by cursor took 0.37 ms.
These are server-side measurements, excluding network and browser costs.

## Placement and remote execution

- One 100,000-request run sustained 1.35 million grants/s without permits
  and 917,000 grants/s with one serial permit.
- With four requests per session, four worker slots and two weighted queues,
  throughput fell from 277,000 to 60,800 to 7,870 grants/s at 10, 100 and
  1,000 competing sessions. At 1,000 sessions, `pick` accounted for 87% of
  CPU samples, including 43% in placement. With 512 requests and 4, 16 or
  100 heterogeneous agents, throughput was 942,000, 538,000 and 189,000 grants/s.
- Authenticated loopback ran one echo per connected agent. At 1, 10 and
  100 agents, it took 28.4, 63.8 and 639 ms per run on ext4 versus 1.04,
  4.92 and 19.0 ms on tmpfs. The last two disk cases both delivered about
  157 receipts/s. A separate 100-agent trace showed 100 receipt-file and
  100 directory syncs in addition to SQLite writes. All agents shared one
  machine and filesystem; network distance and independent worker disks
  were not measured.

## Artifacts

Same 102.4 MB of source data in both trees, excluding archive overhead:

| Files | Resnapshot | Verify | Receive locally | Materialize |
|---|---:|---:|---:|---:|
| 1 | 225 ms | 103 ms | 219 ms | 80 ms |
| 100,000 | 903 ms | 108 ms | 332 ms | 2,379 ms |

Extraction showed a much larger gap than verification. A separate
1,000-file extraction across ten directories issued 1,000 `mkdirat`
calls returning `EEXIST`. That identifies avoidable work; it does not
attribute the entire gap to those calls.
