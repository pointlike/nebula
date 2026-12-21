# Performance benchmarks

See the [13A baseline](baseline.md) and [13B before/after measurements](optimizations.md),
including the native Make comparison and the tradeoffs of each optimization.
For a short mixed workload with bounded storage, see the
[stability harness](stability.md). The [Linux 6.18 build](../examples/linux/README.md)
is a separate, opt-in trial with a shared native and Nebula recipe.

Run from the repository root. On a fresh checkout, generate the embedded
[dashboard](../README.md#build-from-source) with `npm run build:dashboard`.
These are native Go benchmarks: regular
`go test ./...` compiles them but does not run the workloads. There are no
new dependencies in the Nebula binary.

```sh
# One pass, including the native and Nebula builds.
GOMAXPROCS=4 go test -p 1 -run '^$' -bench . -benchmem -benchtime=1x \
  ./benchmarks ./internal/orchestration ./internal/engine ./internal/scheduler \
  ./internal/history ./internal/cluster ./internal/artifact ./internal/dashboard \
  ./internal/simulation ./internal/fleet

# Snapshot 1,000 connected agents, plan an upgrade, then replay 20 jobs
# with ten different batches of 100 agents removed.
GOMAXPROCS=2 go test -p 1 -run '^$' -benchmem -benchtime=250ms \
  -bench '^Benchmark(FleetThousandAgents|BuildPlan1000)$' \
  ./internal/cluster ./internal/fleet

# Snapshot an extension, invoke a tiny handler, then inspect 1,000 providers.
GOMAXPROCS=2 go test -p 1 -run '^$' -benchmem -benchtime=320ms -count=3 \
  -bench '^Benchmark(Load|Extension|Extensions1000)$' \
  ./internal/extension ./internal/local ./internal/fleet

# Resolve through a tiny provider and compare bound and ordinary handlers.
GOMAXPROCS=2 go test -p 1 -run '^$' -benchmem -benchtime=400ms -count=5 \
  -bench '^Benchmark(Call|BoundExtension|Extension)$' \
  ./internal/provider ./internal/local

# Analyze one module with 200 pipelines and poll a 1,024-file import graph.
GOMAXPROCS=2 go test -p 1 -run '^$' -benchmem -benchtime=500ms -count=5 \
  -bench '^Benchmark(AnalyzeLarge|PollLargeClosure)$' \
  ./internal/lint ./internal/dev/watch

# Independent compiler fixture.
GOMAXPROCS=4 go test -run '^$' -bench '^BenchmarkKernelBuild$' \
  -benchmem -benchtime=1x ./benchmarks
```

`-p 1` keeps packages from competing. Temp trees, stores and databases live
under Go's test temp directory. **Set `TMPDIR` to a directory on the disk
being evaluated.** On some Linux systems `/tmp` is memory backed. SQLite uses
Nebula's WAL and `synchronous=FULL` settings in either case. A tmpfs control
helps separate storage latency from CPU costs but is not a durability test.

## What is timed

- [Kernel-style build](kernel_test.go): see below for the native control,
  isolated configurations and exactly what the phase counters include.
- [Static analysis](../internal/lint/lint_test.go) checks the same generated
  module with (`check`) and without (`dev`) collecting grant requirements.
  [Watch mode](../internal/dev/watch/watch_test.go) measures an idle file
  scan, excluding initial compilation, the polling interval and debounce.
  See [developer feedback](../ARCHITECTURE.md#milestone-23-developer-feedback)
  for save-to-prompt latency and ordinary execution measurements.
- [Orchestration](../internal/orchestration/benchmark_test.go): compile the
  same TypeScript module, start an empty run on a compiled program, then run
  integer increments sequentially, with `all`, or with `map` at concurrency
  eight (`Map8`) or 64 (`Map64`). Each execution gets a fresh VM and the
  same eight-worker limit. `Memory/Live` has no history; `Memory/Replay`
  reads a completed in-memory journal. SQLite live runs use
  fresh IDs, and replay loads the completed run from disk. Every shape checks
  output order and effect counts; replay must execute zero handlers and
  append zero events. `commits/op` counts successful SQLite journal appends;
  batch sizes depend on which results are ready when the owner wakes.
- [Engine](../internal/engine/engine_test.go): compare bare Go handlers
  against the end-to-end programs. No TypeScript or VM.
- [Scheduler](../internal/scheduler/benchmark_test.go): a single wide run
  with zero, one or four permit groups, 512 placements across heterogeneous
  agents, four requests per session competing in two weighted queues, and
  rejection/retry against a full queue. `grants/s` includes submission and
  release; `ns/decision` averages a scheduler pass, which may grant multiple
  requests. These benchmarks run no handlers.
- [Simulation](../internal/simulation/runner_benchmark_test.go): 100,000
  virtual attempts on a 16-slot agent. `fanout` submits one wide graph,
  `arrivals` streams single-step runs and `contention` admits batches of
  ten steps at once across many runs. Includes scheduler sessions, event
  processing and aggregate reporting. Excludes parsing, capture, comparison
  studies and trace retention. Checks attempt counts and completion.
- [Extension loading](../internal/extension/bundle_test.go) reads and hashes
  a 1 MiB bundle. [Execution](../internal/local/extension_test.go) measures
  one Unix shell invocation, including workspace setup, JSON exchange and
  cleanup, from an already loaded bundle. Real interpreter startup and
  handler costs vary. [Discovery and replay](../internal/fleet/extension_benchmark_test.go)
  distribute 64 two-handler bundles across 1,000 synthetic agents. The
  two-run study removes one bundle and checks that unrelated work finishes.
  Times exclude database reads, HTTP and UI rendering.
- [Provider calls](../internal/provider/client_unix_test.go) materialize
  a captured bundle and run a Unix shell lookup with a small base64 reply.
  [Bound execution](../internal/local/bindings_test.go) supplies an
  environment-backed secret file to a tiny handler, checks its result and
  cleans up. These isolate two different costs. Neither includes network
  access, lease renewal or revocation. See the [milestone 22 results](../ARCHITECTURE.md#milestone-22-secrets-and-resources).
- [Distributed loopback](../internal/cluster/benchmark_test.go): one tiny
  echo per connected single-slot agent. Times a new durable engine run
  through the terminal commit with real authenticated WebSockets, lease
  records and receipt files. Enrollment and checking the last run's durable
  authorizations and empty receipt directories are outside the timer. This
  is a protocol/storage benchmark on one machine.
- [SQLite](../internal/history/sqlite_benchmark_test.go): a simultaneous
  burst of one-step Go runs sharing one writer. Throughput includes spawning
  goroutines. Per-run p50/p95/p99 are nearest ranks from releasing the burst
  to terminal commit, including queueing, across `samples` observations.
  This measures writer saturation with a non-cancelable context, so it
  doesn't model a client's timeout or the engine's five-second commit grace
  for cancelable requests. Growth is logical database pages, excluding WAL
  overhead. For read and recovery tests, copy one engine-generated journal
  in bounded transactions, varying IDs but sharing timestamps and values.
  `List` reads every summary. `Page/first` and `Page/deep` fetch 100 newest
  rows and 100 rows halfway through a population with tied timestamps.
  `Inspect` and `Load` access individual runs;
  `NextWake` peeks at the next future deadline. `SignalAndRecover` sends a
  signal, selects a due wait and resumes through terminal commit with no
  build handler. Seeding and replenishing waits are excluded.
- [Artifact trees](../internal/artifact/benchmark_test.go): the same bytes
  in one file and in 1 KiB files, 100 per directory. Resnapshot an unchanged
  tree, verify the archive, receive into an empty store (no network), or
  extract into a private directory. MB/s uses payload bytes; tar headers
  and padding are extra work. Fixture generation, removal and the final
  round-trip digest check are outside the timer.
- [Dashboard](../internal/dashboard/benchmark_test.go): serve a completed
  fan-out from SQLite through `/api/run`, both in full and with a 200-invocation
  window (`detailWindow`), then compare a full `/api/logs`
  response with reading just the last 100 lines by cursor. Reports JSON
  response bytes. Includes inspection and serialization, excludes networking,
  browser rendering and the final response validation.

## Kernel-style build

This is a synthetic C build shaped like a kernel build, not a Linux checkout
or a bootable kernel. It needs a POSIX host, GNU Make, `/bin/sh`, `ar`,
a GCC- or Clang-compatible `cc` and a temporary filesystem that allows
execution. It downloads nothing. Use `-v` to see skipped cases.

The [TypeScript pipeline](testdata/kernel/build.ts) shares one snapshot
between private workspaces for 4 KiB and 64 KiB page configurations. It runs
them serially, each with `make -j4`. The [Makefile](testdata/kernel/src/Makefile)
generates a configuration header, compiles 12 subsystems and an entry point
with depfiles, archives each subsystem into `built-in.a`, then links a
userspace executable. An edit to one subsystem header must rebuild just its
objects, one archive and the final executable. Both cases check the complete
recipe list and run the binary to verify a checksum of all linked units for
each configuration before and after the edit.

| Per operation, both configurations | Default | Large |
|---|---:|---:|
| Clean C compilations | 482 | 1,442 |
| Incremental C compilations | 40 | 120 |

`make` times the six native make processes in fresh trees. `nebula` times
the whole operation from TypeScript compilation through the final SQLite
commit, including source snapshotting and publishing four output artifacts.
Tree generation, initial database/store opening, native source copies,
export for verification and checksum checks are excluded. Compare
`clean-ms/op`, `edit-ms/op` and `incremental-ms/op` first. For Nebula,
`outside-make-ms/op` subtracts its **own** process wall times; `snapshot-ms/op`
is the subset spent in the source and output snapshot handlers. Both costs
are already included in `ns/op`.

## Larger workloads and profiling

`NEBULA_BENCH_SCALE=large` opts in to expensive fixtures. Select one at a
time. Give the process several GiB of free RAM and local disk. A replay
benchmark must also run its seed once even though seeding is outside the timer.
The large SQLite sequential and narrow map cases can take minutes on disk.

```sh
# Launch each case in a separate process to compare peak memory.
# One million virtual attempts. Replace arrivals with fanout or contention.
NEBULA_BENCH_SCALE=large GOMAXPROCS=2 go test -run '^$' -benchmem -benchtime=1x \
  -bench '^BenchmarkSimulate$/^arrivals$' ./internal/simulation

NEBULA_BENCH_SCALE=large GOMAXPROCS=4 go test -run '^$' -benchmem -benchtime=1x \
  -bench '^BenchmarkOrchestration$/^Parallel$/^steps=100000$/^Memory$/^Live$' \
  ./internal/orchestration
# Replace Parallel with Map8 or Map64 to bound outstanding work.
# Replace Memory with SQLite for durable execution, Live with Replay
# for recovery from a completed journal.

NEBULA_BENCH_SCALE=large GOMAXPROCS=4 go test -run '^$' -benchmem -benchtime=1x \
  -bench '^BenchmarkOrchestration$/^Sequential$/^steps=10000$/^Memory$' \
  ./internal/orchestration

NEBULA_BENCH_SCALE=large GOMAXPROCS=4 go test -p 1 -run '^$' -benchmem \
  -benchtime=1x -bench '^Benchmark(ArtifactTree|Dashboard)$' \
  ./internal/artifact ./internal/dashboard

# These seed two separate million-run populations. Allow minutes for setup.
NEBULA_BENCH_SCALE=large GOMAXPROCS=4 go test -run '^$' -benchmem \
  -benchtime=1x -bench '^BenchmarkSQLite(History|Suspended)$/^runs=1000000$' \
  ./internal/history

NEBULA_BENCH_SCALE=large GOMAXPROCS=4 go test -p 1 -run '^$' -benchmem \
  -benchtime=1x -bench '^Benchmark(Fanout|CompetingRuns|HeterogeneousPlacement|DistributedLoopback|SQLiteConcurrentRuns|KernelBuild)$' \
  ./internal/scheduler ./internal/cluster ./internal/history ./benchmarks
```

The [fleet trials](../ARCHITECTURE.md#milestone-20-fleet-operations) also
measure end-to-end HTTP calls and operations with real agent processes.
The Go inventory benchmark measures the snapshot alone, without JSON,
HTTP or client decoding.

Use `-count=5` for multiple samples and a duration like `-benchtime=1s`
for short operations. `ns/op` and `B/op` are per **whole workload** unless
indicated. `B/op` measures cumulative Go heap allocations, not peak memory or
external compiler processes. Where GNU time is installed, add
`-exec '/usr/bin/time -v'` to `go test` for test-process CPU and peak RSS,
including setup. Don't attribute the peak of a whole package to one case.

```sh
out=$(mktemp -d)
GOMAXPROCS=4 go test -run '^$' -benchmem -benchtime=2s \
  -bench '^BenchmarkOrchestration$/^Map8$/^steps=1000$/^Memory$/^Live$' \
  -o "$out/orchestration.test" -cpuprofile "$out/cpu" -memprofile "$out/heap" \
  ./internal/orchestration
go tool pprof -top -cum "$out/orchestration.test" "$out/cpu"
go tool pprof -top -alloc_space "$out/orchestration.test" "$out/heap"
```

Profiles include setup even when Go's benchmark timer is stopped. Collect
them separately from comparison trials. Keep CPU limits, tool versions,
filesystem and benchmark parameters fixed. Alternate revisions and compare
distributions; a single pass verifies the workload, not a speedup.
