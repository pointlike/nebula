# Verification history

[Architecture](../ARCHITECTURE.md) · [Benchmark runner](README.md) · [Release qualification](qualification/README.md)

These are historical measurements and test notes from development. Each
result applies to the build, machine and workload described. For current
release checks, start with the [release process](../RELEASE.md).

## Delivery and verification

The Go integration tests exercise the shared-build CI scenario
with injected handlers and SQLite history. One build feeds concurrent checks,
both failures are observable and publication requires both checks to pass.
The [recovery test](../internal/orchestration/recovery_test.go) exits a process
after the build commit but before the SDK receives it. A fresh process resumes
both checks without dispatching a second build.

The [local build test](../cmd/nebula/local_test.go) compiles and executes debug
and release binaries, exports the published trees and resumes without a live
checkout. It also checks that a missing artifact stops replay. The
[workspace tests](../cmd/nebula/workspace_test.go) exercise the same project in
separate configure, compile, link and check steps, including cancellation,
cleanup and interrupted histories.

The [dashboard integration test](../internal/dashboard/server_test.go) uses
separate writer and reader connections to observe logs before completion and
cancel a live run with queued work.

The [catalog integration tests](../cmd/nebula/catalog_test.go) publish and launch
over HTTP, check runner permissions, race a launch plan against revocation,
exercise reruns after source removal and distinguish recoverable prefixes
from authorized effects. Embedding remains optional: an SDK may eventually
manage the local process without a second implementation of orchestration.

The [access integration tests](../cmd/nebula/access_integration_test.go) cover
delegated runs on a named worker, scoped publication, trigger execution,
group supersession and revocation across a restored signal wait.
[Dashboard tests](../internal/dashboard/access_test.go) exercise filtered
pagination, live stream expiry and independent run-data permissions.
[Account tests](../internal/access/accounts_test.go) exercise competing
setup requests, rollback, last-administrator protection on SQLite and
PostgreSQL, and concurrent password changes. [HTTP tests](../cmd/nebula/account_setup_test.go)
cover the bootstrap token, local opt-in, restart and session revocation.
[Protocol tests](../internal/cluster/protocol_test.go) check that input stays
on the coordinator until durable authorization.

The [durability tests](../internal/orchestration/durable_test.go) advance a
virtual clock across restarts, exercise parallel timers and reject retries
with missing outcomes. The [service tests](../cmd/nebula/serve_test.go) race
two owners against one wake-up and verify cancellation and grant matching.

The [coordinator integration test](../cmd/nebula/coordinator_test.go) runs a
remote workspace through the actual API and agent, verifies streamed logs
and exports the uploaded tree. [Admission tests](../internal/engine/admission_test.go)
exercise interrupted authorizations, concurrent writers and recovery alongside
queued siblings. [Receipt tests](../internal/cluster/recovery_test.go) cover
expiration, duplicates and incorrect agent identity.

[Delivery tests](../internal/trigger/delivery_test.go) cover bounded catch-up,
revision pinning, transactional admission, downstream completion and retention.
[Hook tests](../cmd/nebula/triggers_test.go) exercise authentication, provider
filtering and concurrent retries.

[Observation tests](../cmd/nebula/telemetry_test.go) cover commit conflicts,
replay, administrator access and CLI parity. The
[projection tests](../internal/history/statistics_test.go) exercise restart,
concurrent rebuilds and late completions. [Agent tests](../internal/cluster/usage_linux_test.go)
measure a real process across cancellation and spooling. The scheduler
and telemetry packages include allocation benchmarks for high fan-out and
snapshot collection.

```sh
go test -run '^$' -bench 'Benchmark(Stats|Observe|Snapshot|ExecutionOverview)$' \
  -benchmem ./internal/scheduler ./internal/telemetry ./internal/history
```

In the 9E Linux measurements, `Stats` took about 340 ns with one or 100,000
ready requests and allocated nothing. A histogram observation took about
12 ns with no allocation. An overview of 1,000 indexed runs containing
20,000 step durations took about 5.7 ms. Measure end-to-end overhead
separately: compare identical pipelines and host grants with fresh databases,
alternate the binaries, and report both CPU time and elapsed time. The
default budget is under 2% with optional exporters disabled.

For the source fan-out check, 12 clients submitted 500 events to two
subscriptions, producing 1,000 lightweight runs per trial. Across eight
alternating pairs on four Linux cores, the median paired change was +0.93%
elapsed and +0.85% coordinator CPU time. All runs passed with no pending
payloads. Individual timings varied substantially with host load; these
figures describe this workload, not an upper bound.

The [signal integration tests](../cmd/nebula/signal_test.go) cover early
delivery, pinned wakes, competing owners, cancellation, private payloads,
source and runner boundaries, and replay across independent CLI calls.
The [engine tests](../internal/engine/signal_test.go) also simulate a receipt
winning the write lock after a timeout or timer has been selected.

For the milestone 10 scale check, we copied the SQLite rows of one suspended
run to seed 1,000 and 100,000 waits on Linux tmpfs. Startup through the first
telemetry request took 13 ms and 186 ms respectively, with 22 and 23
goroutines and zero active attempts. Eight clients signaled 500 randomly
selected runs; all 500 finished in 1.35 s and 1.24 s respectively.
This measures indexed waking and recovery, not launch throughput or
physical disk latency.

The [host crash test](../cmd/nebula/recovery_test.go) kills standalone and
coordinator processes between an effect and its result. It checks live-owner
exclusion, a second interruption, pending cancellation, recovery without a
checkout, and separate retry and recovery counts.

The [placement](../internal/scheduler/environment_test.go),
[replay](../internal/engine/environment_test.go) and
[transport](../internal/cluster/environment_test.go) tests exercise pins, grants
and workspace identity. [Runtime tests](../internal/local/container_test.go)
exercise CLI argument boundaries, cache isolation, cancellation and cleanup
with test doubles. On a Linux worker, run the real [isolated build](../examples/isolated.ts)
and replay it with an empty `PATH`:

```sh
NEBULA_TEST_CONTAINER_RUNTIME=docker go test ./cmd/nebula -run '^TestIsolatedBuildAndReplay$' -count=1
```

For milestone 12, three rotating trials on Linux amd64 with warm images
gave these median end-to-end times. The remote worker ran on the same
machine over loopback. Local and remote Docker produced identical artifact
digests in both fixtures. The host used its own compiler.

| Fixture | Host override | Local Docker | Remote Docker |
| --- | ---: | ---: | ---: |
| Debug and release, four commands in two workspaces | 57 ms | 646 ms | 826 ms |
| 97 C files, one `make -j2` command | 709 ms | 924 ms | 954 ms |

Container startup dominates tiny commands. For a build with many translation
units, let the build tool schedule them within the CPU reservation. Separately,
ten alternating pairs of `BenchmarkExecute` against the pre-12 engine gave
median paired changes of +0.09% (one step) and +0.92% (64 steps) in memory,
and +1.03% and −0.73% on SQLite on tmpfs. Host load varied between pairs.

**Milestone 13A** establishes a [reproducible benchmark suite](README.md),
including a [kernel-style build](testdata/kernel/build.ts) with a
native Make control. Large cases are opt-in. The [measured baseline](baseline.md)
prioritizes improvements that preserve authorization, result commits and
replay order.

**Milestone 13B** [compares those optimizations](optimizations.md).
The SQLite journal and remote lease ledger independently group waiting writes.
Each writer takes ready requests only; a group has one durable commit and no
timer. A claimed caller waits for the outcome before authorizing effects or
delivering results. Journal savepoints isolate individual conflicts. The
dashboard uses indexed history windows and separate read connections; its
live feed starts with a fresh snapshot on every reconnect. The scheduler
indexes equivalent waiting heads and falls back to checking candidates
individually when their eligibility or aged priority can differ.

**Milestone 14** adds [maintenance tests](../internal/maintenance) and a
[CLI round trip](../cmd/nebula/maintenance_test.go) that backs up a suspended
build, restores it, delivers a signal and replays without repeating the
logged effect. On Linux, a separate stress check cloned one four-event run
with logs, previews and a checkpoint to 200,001 runs. With a pin outside
the newest 20, pruning was killed after 256 retirements. Restart took 25 s,
including planning, and retired exactly 199,980 IDs in total. During cleanup,
40 CLI runs launched one at a time took 36 ms median and 238 ms maximum.
The pinned run replayed, and `verify` and SQLite integrity
checks passed. This measures a short-journal workload, not a latency bound.

For the execution overhead check, eight alternating pairs of twelve
1,000-step parallel SQLite runs on four Go processors gave median paired
elapsed changes of +0.4% live and +0.5% replay with cleanup disabled.
To measure the storage paths independently:

```sh
NEBULA_BENCH_SCALE=large go test -run '^$' -bench 'Benchmark(DatabaseReportSparse|HistoryPrune)$' \
  -benchtime=1x -benchmem ./internal/maintenance
```

**Milestone 15** adds [scoped placement](../internal/scheduler/benchmark_test.go)
and [scoped history](../internal/history/sqlite_benchmark_test.go) benchmarks.
On Linux amd64 with two Go processors, the median of five 1,000-request
placement samples was 635 µs unrestricted and 638 µs with a one-agent
scope. The scope added five allocations per run. In six alternating pairs
against the pre-15 scheduler, median changes in unrestricted fan-out and
16-agent heterogeneous placement were under 0.2%. Individual timings varied
substantially. A 50-row page from 10,000 interleaved catalog runs took
0.68 ms with catalog-wide visibility and 1.56 ms when one in ten runs was
visible (median of three samples). Reproduce the scoped comparisons with:

```sh
GOMAXPROCS=2 go test -run '^$' -bench '^BenchmarkScoped(Placement|History)$' \
  -benchtime=500ms -benchmem -count=5 -p=1 ./internal/scheduler ./internal/history
```

**Milestone 16** adds generated starters, a [packaged SDK](../scripts/build-sdk.mjs),
[`nebula check`](../cmd/nebula/check.go), source diagnostics, shared simulation
fixtures and opt-in npm imports. `npm run test:pack` installs a tarball in a
clean consumer and checks declaration emission under NodeNext and Bundler.
The [standalone replay test](../cmd/nebula/packages_test.go) upgrades and removes
the package, replays without repeating effects, then verifies rejection of
changed local code and corrupted checkpoints.
The [conformance suite](../internal/orchestration/conformance_test.go) runs
shared scenarios in Node and Sobek. It compares results, failures,
task edges, attempts, idempotency keys and virtual time with one FIFO worker
to make dispatch order comparable.

With the binary already built and an empty executable search path,
`nebula init`, `nebula check` and `nebula run build.ts` took 35 ms together
(median of five fresh directories). An independent npm consumer published
two revisions of a helper, removed `node_modules` and launched both revisions
on a remote agent. Each returned the digest for its own package sources.

On Linux amd64, six paired samples of `BenchmarkOrchestration` on separate
cores, swapping cores each pair (`GOMAXPROCS=1`, `-benchtime=720ms`),
measured a median compile time of 4.33 ms before and 4.65 ms after adding
source maps and package support. Compilation allocated about 58 KiB more
(3.5%). Fresh VM startup added one allocation; median time was 233 µs
before and 229 µs after. Allocated bytes for 100 sequential and 1,000
parallel in-memory steps differed by less than 0.01%; timing varied too
much to infer a change in throughput. The stripped binary grew by 192 KiB.

**Milestone 17** adds [structured child runs](../cmd/nebula/children_test.go)
and [child simulation](../sdk/testing-children.test.ts). Recovery tests reopen
SQLite between dispatch, suspension, admission, child start, child finish
and parent delivery. A canceled reservation cannot start after recovery.
The [matrix example](../examples/matrix.ts) built x86-64 and AArch64 objects
from one snapshot. Both exported ELF headers, replay and the restored
artifact store were checked. A separate three-level tree resumed from
backup after a signal to the leaf and replayed the same result. Timing out
a running leaf from the foreground CLI canceled all three levels durably.

In a Linux loopback trial, a bounded map of 1,000 services (concurrency 64)
sent one SHA-256 step per child to a separate labeled agent. Submission to
final output took 14.8 s. All ordered digests matched, each child had one
authorization, and all private request and outcome slots were cleared.
The parent recorded 50 delivery batches. The SQLite file was 5.3 MiB
before pruning. Pruning retired all 1,001 runs together and preserved
1,000 remote receipt acknowledgements. `verify` passed before and after.
Each child pays for its own VM and history; use inline calls for simple
reuse. This trial measures orchestration of tiny tasks on one host.

For anonymous local runs, direct notifications removed a 5 ms polling
delay per sequential child. With `--jobs 1`, a CLI invocation awaiting 100
no-op children in sequence took about 62 ms instead of 550 ms in two
local checks. A virtual-clock test also checks that no timer needs to fire
to deliver a child result alongside a blocked worker.

Repeating the six-pair `BenchmarkOrchestration` comparison above on bundles
without children gave these medians. Paired changes use the median of
individual ratios; shared host load makes small timing differences noisy.

| Ordinary workflow | Before | After | Paired change |
| --- | ---: | ---: | ---: |
| Compile | 4.59 ms | 4.85 ms | +5.65% |
| Start a VM | 231.5 µs | 230.2 µs | −0.36% |
| 100 sequential steps, in memory | 6.17 ms | 6.24 ms | +0.43% |
| 1,000 parallel steps, in memory | 51.61 ms | 51.88 ms | −0.37% |

Compilation allocated about 79 KiB more. VM startup added one allocation;
execution allocation counts were unchanged. The stripped Linux amd64
binary grew by 164 KiB.

## Milestone 18: Reliability and release checks

The [reference workflows](../examples/workflows/README.md) run unchanged on a
standalone CLI and coordinator. In a separate-agent trial, four CI children
checked one shared input tree. The release and incident workflows suspended,
both peers restarted, and an external signal and routed event resumed the
original runs. Repeated producer input returned the same receipt and one
launch; changed content with the same ID returned 409. The
[self-build](../RELEASE.md) produced byte-identical CLI and SDK artifacts to a
direct build and installed them into a fresh starter.

The SDK review found that simulation could reject a slow child or return
success after cancellation during a retry even though the engine still had
outstanding work. Twelve Node/Sobek scenarios now include race winners with
timers, children and retry backoff. Both sides preserve the winning value
while draining previously dispatched work. Simulator permits are shared
across children; consumed callbacks are discarded in batches. The trace
and typed call history still scale with the number of invocations and
attempts. `map` limits concurrent demand, not the size of a returned array.

### Fault and resource checks

- [Seeded recovery](../internal/orchestration/seeded_recovery_test.go) compares
  parallel DAG results with an independent evaluation. Losing a write or its
  acknowledgement must preserve recorded checkpoints and either produce the
  original result or consistently refuse an unknown effect. Seeds 1–60
  passed under the race detector. To reproduce a single case:
  `NEBULA_TEST_RECOVERY_SEEDS=42 go test -count=1 -run '^TestSeededRecovery$' -v ./internal/orchestration`.
- [Process drills](../cmd/nebula/fleet_failure_test.go) kill real loopback peers
  after artifact publication, drop an acknowledgement, corrupt a receipt
  and lose cancellation during disconnect. The tests check an external
  effect marker, original result, permit release and worker cleanup.
- [Page limits](../internal/history/storage_fault_test.go), a
  [commit failure](../internal/maintenance/retention_fault_test.go) and
  [backup stream faults](../internal/maintenance/backup_fault_test.go) exercise
  rollback, cleanup and retry without filling a filesystem.
- A 35-second [mixed workload](stability.md) under `-race` on
  tmpfs completed 50 cycles, 100 resumes and 550 grants. Two goroutines
  and six descriptors remained at each sample. Retained heap increased
  about 38 KiB; the largest database and WAL samples were 168 and 644 KiB.
  An idle coordinator with metrics enabled used 0.03 CPU seconds over the
  last 25 seconds of a 30-second sample, with 16 open descriptors and RSS
  near 28 MiB. These short checks do not establish long-term stability,
  power-loss durability or performance on a growing database.

### Builds and timing

The [Linux 6.18 recipe](../examples/linux/README.md) used GCC 16.2.1, GNU Make
4.4.1, `-j3` and tmpfs on Linux amd64. One extraction fed two serial
`tinyconfig` builds. Both final configs, both `bzImage` files and the
manifest matched byte for byte across all three paths. The 672,768-byte
image without `PRINTK` and 726,016-byte image with it passed x86 header
checks. `verify` passed on both databases. Standalone replay with an empty
executable search path returned the identical artifact and left all 46
journal events unchanged.

| One trial per mode | End to end | `bzImage` off | `bzImage` on |
| --- | ---: | ---: | ---: |
| Native control | 212.94 s | 91.34 s | 102.49 s |
| Standalone | 188.62 s | 89.21 s | 81.58 s |
| Coordinator + loopback agent | 201.92 s | 85.44 s | 98.04 s |

These are validation runs under variable host load, not a speed ranking.
Keep Make responsible for compiler scheduling. The regular kernel-style
fixture took 3.71 s total for both paths, including clean and incremental
checks. The full Linux archive and builds are opt-in.

Against the milestone 17 tree (`72d3fc0`), six pairs of
`BenchmarkOrchestration` on an i7-1165G7 used Go 1.27.4, `GOMAXPROCS=1`,
720 ms samples and separate cores swapped each pair. The two timing columns
are sample medians. Changes are medians of the paired ratios.

| Workload | Before | After | Paired change |
| --- | ---: | ---: | ---: |
| Compile | 4.790 ms | 4.782 ms | −0.07% |
| Start a VM | 235.6 µs | 233.3 µs | −0.07% |
| 100 sequential steps, in memory | 5.734 ms | 5.714 ms | −0.01% |
| 1,000 parallel steps, in memory | 48.03 ms | 48.59 ms | +0.39% |

Individual pairs varied more than these median changes. Median allocations
per operation differed by at most one. `go build -trimpath -ldflags '-s -w'`
grew from 29,667,591 to 29,696,263 bytes (+28 KiB).

## Milestone 19: Shared infrastructure

The [fleet test](../cmd/nebula/ha_fleet_test.go) uses two coordinator processes,
an agent with one slot and PostgreSQL. It cuts the leader after the first
command writes a marker and two queued IDs are acknowledged. The standby
must promote within ten seconds, adopt the same authorization and finish
all three commands with one start and one finish each. The paused variant
resumes the old process and requires it to reject a submission. Separate
[driver tests](../internal/postgres/postgres_test.go) hold open a transaction
and `RETURNING` rows to exercise promotion exclusion and stale commits.

Independent loopback drills used PostgreSQL 16, SeaweedFS 4.48, TLS with
agent client certificates, two coordinators and two agents. A child ran a
gated C build on one agent. The second fetched the executable from S3,
ran it and returned a new archive. Times below measure fault injection to
the successor's successful `/leaderz` response, not job completion.

| Fault during the command | Ready successor |
| --- | ---: |
| Stop leader with zero drain grace | 0.76 s |
| Kill leader | 4.71 s |
| Disconnect leader from PostgreSQL | 4.70 s |
| Pause leader, resume after promotion | 4.78 s |
| Kill leader and primary, promote synchronous standby | 5.02 s |

All five builds finished. The external marker showed one start per build;
the downloaded result matched both its SHA-256 digest and expected contents.
The crash case held the command past its original 30-second lease. On the
promoted database the parent, child and signal-driven run all had terminal
events, two exports remained and the submission queue was empty. Retrying
the acknowledged event returned the original receipt. These are bounded
observations, not a latency guarantee or exactly-once external effects.

The [S3 integration test](../internal/artifact/s3_endpoint_test.go) checked
multipart uploads, conditional publication, cold and warm reads and stale
delete rejection. An offline collection removed a 12-byte orphan and
verified all retained objects. [Fault tests](../internal/maintenance/remote_test.go)
covered a foreign owner, wrong volume, missing and corrupt exports, live
roots and election exclusion after an ambiguous delete. The dashboard
showed a real epoch change; the infrastructure view fit 1440, 390 and
320 pixel viewports with both detail panels expanded.

Against milestone 18 (`3b99bc8`), six pairs used the same single-processor,
720 ms, alternating-core method as above. Times are sample medians. The
final column is the median change within pairs.

| Workload | Before | After | Paired change |
| --- | ---: | ---: | ---: |
| Compile | 6.741 ms | 6.686 ms | −0.18% |
| Start a VM | 319.6 µs | 318.4 µs | +0.22% |
| 100 sequential steps, in memory | 9.392 ms | 9.357 ms | −0.99% |
| 1,000 parallel steps, in memory | 71.22 ms | 71.57 ms | −0.09% |

Median allocations differed by at most one. A stripped native build with
`-trimpath -buildvcs=false` grew from 29,696,263 to 30,712,071 bytes
(+992 KiB). The static self-build produced a 30,580,896-byte Linux amd64
CLI and a matching SDK tarball, both byte-identical to the bootstrap build.

## Milestone 20: Fleet operations

The [restart test](../cmd/nebula/fleet_http_test.go) checks the canary hold
through coordinator replacement, reconnect, scoped access, ordinary
undrain, premature advance and abort. The [ledger tests](../internal/cluster/rollout_test.go)
exercise SQLite and PostgreSQL: lose availability during a transaction,
change a manifest before release, withhold an acknowledgment, retry a
stale revision, recover from an inter-batch pause and start a new rollout.
The [lifecycle tests](../internal/cluster/fleet_test.go) also cover adoption
under quarantine and failed writes with no partial gate change.

An independent loopback trial used ten one-slot agents. During maintenance
of the only GPU-labelled agent, the other nine continued running work.
The pinned workspace wrote each of its two markers once. Removing that
agent in a one-hour replay reduced completions from 11 to 9, left two
attempts unplaceable and identified `driver` as stalled. The label was a
placement constraint; the trial needed no physical GPU. A second build
advertised version `0.1.1`. The rollout restarted the coordinator during
the canary, rejected premature advancement and completed batches of
1, 3, 3 and 3 with a floor of seven. A post-upgrade digest matched.

Both directions of v5 interoperability executed real work against
`c99769b`. A synthetic v8 registration received an explicit rejection.
Temporarily moving an empty receipt directory blocked admission and
maintenance exit. Restoring it allowed a verified exit and a successful
command. With mutual TLS, doctor warned about both two-day certificates
even after the files were removed. Enrollment without a certificate failed.
Chromium exercised inventory, quarantine, maintenance, bulk controls,
the forecast, both batches of a live upgrade and doctor at 1440, 390
and 320 pixels.

On Linux amd64 with Go 1.27.4 and `GOMAXPROCS=2`, 1,000 authenticated
synthetic v6 agents joined a SQLite coordinator on tmpfs in 0.35 s.
They sent heartbeats but ran no commands. Nine loopback HTTP samples per
operation included response transfer and Python JSON decoding. Inventory
also returned the embedded executor. The upgrade plan used a single
canary, batch size 25 and minimum availability 950.

| Operation | Median | Observed range |
| --- | ---: | ---: |
| List inventory | 13.65 ms | 13.28–23.14 ms |
| Drain 1,000 | 18.25 ms | 17.71–20.46 ms |
| Undrain 1,000 | 19.06 ms | 17.79–19.63 ms |
| Plan 41 batches without replay | 2.00 ms | 1.77–8.23 ms |

The [native benchmarks](README.md) measured 0.63 ms for the
snapshot alone and 0.94 ms for a 1,000-batch upgrade plan. A baseline and
ten maintenance replays of 20 jobs on 1,000 agents took 10.02 ms total.
These are bounded loopback and in-memory measurements.

Six 500 ms pairs compared `c99769b` with the fleet build on separate
cores, swapping assignments each pair, `GOMAXPROCS=1`. The median
within-pair changes were +0.37% for 1,000 scheduler grants without
permits, −0.27% for one loopback agent and +0.29% for ten. Individual
pairs ranged from −10.78% to +7.53%. Median allocations differed by at
most one. The stripped native binary with `-trimpath -buildvcs=false`
grew from 31,318,279 to 31,629,575 bytes (+304 KiB).

The full Go race suite with PostgreSQL 16, vet, module checks, 121
TypeScript tests, the packed SDK consumer and the dashboard build passed.
The [offline self-build](../RELEASE.md) reproduced the 31,498,400-byte
static Linux amd64 executable and 46,907-byte SDK tarball byte for byte.
The starter ran with only the new binary on `PATH`.

## Milestone 21: Process extensions

The [integration tests](../cmd/nebula/extension_integration_test.go) reject
same-version code substitution, replay from a relocated copy without a
second effect, and edit the installed source after registration. The
[protocol tests](../internal/cluster/extensions_test.go) cover v5 exclusion,
wrong pins and handler lists, reconnects, live adoption, inventory restore
and acknowledgments for invalid results. The [SDK tests](../sdk/extension.test.ts)
and [VM tests](../internal/orchestration/extension_test.go) exercise lazy
validation, sharing, mocks, imported packages, simulation and replay.

An independent loopback trial used a coordinator with no interpreter on
`PATH` and three real worker processes. A mismatched installation left a
run queued until an exact provider arrived. A retry preserved its key;
malformed and flooding stdout each produced one invocation. Twelve
contending runs completed, and cancellation cleared the receipt spool.
Removing both JUnit providers in a 24-hour replay reduced completions from
18 to 17 and stalled `test-report`. Losing only one preserved all 18.
Chromium verified the provider inventory, comparisons, validation and
refresh at desktop and mobile widths (1440, 390 and 320 pixels).

On SQLite, a signal did not wake a run under a changed bundle. Restoring
the original directory in a reordered grant list resumed it without
repeating the prior step. Killing the coordinator during another invocation
and restarting both sides recovered one authorization, one effect and one
acknowledged receipt. Mixed binaries in both directions ran built-ins
against `c99769b` (v5) and `7bbad37` (v6 without extensions).

A separate PostgreSQL 16 drill substituted a gated process handler for
`exec` in the [HA fleet test](../cmd/nebula/ha_fleet_test.go). After a leader
crash and, separately, a pause and resumption of the stale leader, the
successor adopted the live attempt before the gate opened. Its original
authorization timestamp was unchanged. The active job and two queued jobs
each wrote one start and one finish marker with no recovery repeat.

On Linux amd64, Go 1.27.4 and tmpfs, three 320 ms samples at `GOMAXPROCS=2`
gave these [native benchmark](README.md) medians:

| Operation | Time | Go heap bytes/op |
| --- | ---: | ---: |
| Snapshot and hash a 1 MiB bundle | 1.14 ms | 1,063,514 |
| Materialize, invoke a tiny shell handler and clean up | 1.13 ms | 17,055 |
| Discover 128 handlers across 1,000 agents | 0.43 ms | 382,324 |
| Compare two runs before and after bundle removal on that fleet | 2.12 ms | 2,525,699 |

These are in-process measurements apart from the shell invocation.
Budget separately for real interpreter startup, external I/O, historical
capture and HTTP. Six 500 ms pairs compared ordinary work against
`7bbad37`, pinning each binary to a separate core and swapping cores each
pair with `GOMAXPROCS=1`. Median paired time changed by +2.68% for
compilation, −0.83% for VM startup, −0.36% for 1,000 parallel steps and
+0.54%/+0.47% for one/ten loopback agents. All observed ranges crossed
zero. Median single-agent allocations fell from 583 to 573 per run.
The stripped native binary grew from 31,629,575 to 31,858,951 bytes
(224 KiB) with `-trimpath -buildvcs=false`.

The full Go race suite with PostgreSQL 16, vet, module checks, 126
TypeScript tests, the packed SDK consumer and the dashboard build passed.
The [offline self-build](../RELEASE.md) reproduced the 31,727,776-byte static
Linux amd64 CLI and 48,571-byte SDK tarball byte for byte. Both example
pipelines and all four handler fixtures passed with the exported CLI.

## Milestone 22: Secrets and resources

The [integration tests](../cmd/nebula/binding_integration_test.go) cover
static checks without credential lookup, rotation, effect-free replay,
selector substitution and remote denial before resolution. [Worker tests](../internal/local/bindings_test.go)
exercise private files, cache bypass, output screening, expiry and
revocation. [Protocol tests](../internal/cluster/bindings_test.go) cover
incompatible offers, adoption and definitive post-success failures
across reconnect. [Virtual time](../internal/secrets/lease_test.go) covers
stalled renewal, partial acquisition and bounded reverse cleanup.

Independent Linux trials used disposable infrastructure:

- A real `npm publish` authenticated and delivered a tarball to a private
  loopback registry. A Docker Alpine process read its secret, failed to
  write the read-only mount and exported `.` without the credential.
- An external provider provisioned temporary PostgreSQL 16 roles and
  databases. A migration and query succeeded beyond the initial TTL with
  two renewals. Both success and interruption revoked access and removed
  the test roles and databases.
- A remote signing run queued with mismatched and pre-bindings workers.
  It signed once, waited for a signal and signed again on another worker
  with a rotated key. Both signatures matched independent calculations.
  Twelve further runs shared two slots. Scanning the local journal, worker
  files, logs and simulation export found no test tokens or private selector.
  Replay completed 13 runs with two eligible workers, 13 after removal on
  one and zero after removal on both. Chromium checked both projections,
  lazy loading, invalid windows and refresh at 1440, 390 and 320 pixels.
- Across two SQLite coordinator restarts, a changed provider configuration
  left the signaled workflow waiting while two other submissions finished.
  Restoring the original profile resumed it on the rotated worker.
- A temporary variant of the [PostgreSQL HA drill](../cmd/nebula/ha_fleet_test.go)
  bound an acquired key to the gated command. The worker alone had the
  bootstrap credential. After a leader crash and separately after a pause and
  return of a stale leader, the successor adopted the active attempt.
  Each active and queued job produced one pair of effect markers.

Five 400 ms samples on Linux amd64, Go 1.27.4 and tmpfs with
`GOMAXPROCS=2` gave these [benchmark](README.md) medians:

| Operation | Time | Go heap bytes/op | Allocations/op |
| --- | ---: | ---: | ---: |
| Resolve via a tiny shell provider | 0.84 ms | 9,592 | 145 |
| Invoke a shell handler | 1.13 ms | 16,994 | 151 |
| Invoke with an environment-backed secret file | 1.17 ms | 16,480 | 197 |

These are separate local process measurements. Bound handlers suppress
log delivery. Budget separately for real interpreters, external I/O and
lease operations.

Six 500 ms pairs compared ordinary work with `8f2902d`, each process on
its own core, swapping assignments each pair with `GOMAXPROCS=1`.
Compilation increased from 7.42 to 8.51 ms (median paired change +14.63%).
The expanded SDK is part of the compilation input. VM startup changed
by −0.50%. For 1,000 parallel steps, SQLite execution and replay changed
by −0.01% and +0.57%. Loopback runs changed by +0.24% with one agent and
−0.67% with ten. All these timing ranges except compilation crossed zero.

Larger placement options initially increased median scoped scheduling time
by 5.73%. Validating in place and allocating small blocks of tickets brought
the final paired change to +0.65%. Per 1,000 scoped grants, allocations
fell from 2,327 to 1,452 while heap bytes rose from 376,810 to 408,818.
The stripped native CLI grew from 31,858,951 to 32,096,519 bytes (+232 KiB)
with `-trimpath -buildvcs=false`.

The full Go race suite with PostgreSQL 16, vet, module checks, 131
TypeScript tests, the packed SDK consumer and the dashboard build passed.
The [offline self-build](../RELEASE.md) reproduced the 31,969,440-byte
static Linux amd64 CLI and 51,050-byte SDK tarball byte for byte. All
nine provider cases, the live resource check and signing example passed
with the exported CLI.

## Milestone 23: Developer feedback

The [CLI tests](../cmd/nebula/dev_test.go) replay a run after removing its
input file, compare changed return values, change step arguments and
invalidate a pending sibling. An injected signal leaves the original
suspension intact. Durable resume still rejects the edited program.
[Recording tests](../internal/dev/recording/tape_test.go) cover retries, joined
completions, child results, corrupt checkpoints and a live WAL. The
[explanation tests](../cmd/nebula/explain_test.go) exercise administrator
and project-scoped views of stalled and failed work.

The offline npm release matched all six recorded calls after moving its
artifact store away. The CI parent reproduced its result with four
recorded child completions. A PostgreSQL migration extension failed once
and committed on its second attempt. Both credential paths disappeared.
With the bundle removed, replay produced the same result. Changing the
retry delay required two new fixture replies and advanced two virtual
minutes. The table still contained one migration. The Linux scenario
ran all 15 requests with fixtures, including both kernel configurations;
this qualification exercised orchestration without recompiling Linux.

A pseudo-terminal trial on Linux amd64 used a small entry importing one
helper. Twelve atomic replacements of that helper took a median 131 ms
from save to the next prompt. The trial also repaired a missing import
and a syntax error, changed the fixture and injected a failure. Fifty
resets took a median 0.23 ms each. Peak resident memory was about 38 MiB.
A separate cold-process check of an entry plus 200 imports took 58 ms
before and 59 ms after (seven samples each, warm filesystem).

Five alternating pairs of [orchestration benchmarks](../internal/orchestration/benchmark_test.go)
compared the ordinary production path against `3860491`, with Go 1.27.4,
`GOMAXPROCS=2`, 500 ms samples and SQLite on tmpfs. These are medians,
not guarantees of small speedups or slowdowns.

| Operation | Before | After |
| --- | ---: | ---: |
| Compile | 5.08 ms | 5.18 ms |
| Start empty VM | 225 µs | 224 µs |
| Execute 100 sequential steps with SQLite | 34.52 ms | 33.57 ms |
| Replay the same history | 6.61 ms | 6.52 ms |

The stripped native binary grew from 32,096,519 to 32,317,703 bytes
(+216 KiB). The Go race suite with PostgreSQL 16, vet, module checks,
142 TypeScript tests, the packed SDK consumer and the dashboard build
passed. The offline self-build reproduced the 32,190,624-byte static
CLI and 55,978-byte SDK package byte for byte. All three generated
starters passed preview, type checking and Node tests with that package.

## Milestones 24–25: Forecast and failure checks

The [capture round trip](../internal/simulation/capture_history_test.go)
executes a run, strips private data and replays its graph. The
[CLI integration test](../cmd/nebula/simulate_test.go) removes the original
database and source before running the saved workload. Other tests cover
SQLite and fenced PostgreSQL recording, administrator access, correlated
retries, counterfactual isolation, seeded iteration order, lost workspaces,
overlapping outages, late receipts and [dynamic fallback](../examples/simulation).
The [capacity example](../examples/capacity) produces byte-identical JSON
including a capped trace on two successive runs. Removing the sole
compiler blocks all 180 candidate builds.

### Controlled prediction check

The coordinator and two single-slot WebSocket agents ran on loopback.
Only the remote agents matched the `gcc` label. The source workload was
ten real 300 ms process steps, each in its own run, submitted 62 ms apart.
Capture started immediately after the agents connected. Each forecast
used only that four-second capture, clipped to a 2.05-second horizon.
The three changed cases used separate real submissions for validation.
Traffic doubled by submitting two runs at each original arrival. The
temporary drain started at 470 ms and lasted 800 ms. P95 is nearest rank
over runs completed by the horizon.

| Case | Completions, projected / actual | P95 projected | P95 actual | Error |
| --- | ---: | ---: | ---: | ---: |
| Baseline calibration | 10 / 10 | 1,037 ms | 1,040 ms | −0.35% |
| Remove one builder; drain it in the real trial | 6 / 6 | 1,526 ms | 1,516 ms | +0.66% |
| Temporarily drain one builder | 10 / 10 | 1,341 ms | 1,329 ms | +0.87% |
| Double traffic | 12 / 12 | 1,526 ms | 1,541 ms | −0.97% |

These are small, controlled checks with fixed service times. Matching
completion counts means matching throughput for this horizon. The trials
do not establish an error bound for other hardware, service distributions,
long backlogs or changes to workflow logic.

### Performance and integration

On Linux amd64, i7-1165G7, Go 1.27.4 and `GOMAXPROCS=2`, three timed
iterations per [runner benchmark](../internal/simulation/runner_benchmark_test.go)
averaged 89 ms for 100,000-way fan-out, 225 ms for 100,000 one-step
arrivals and 200 ms for 10,000 competing ten-step runs. A single
million-arrival trial took 1.33 s. No handlers ran in these measurements.

The CLI also loaded JSON and produced an unchanged baseline/candidate
report for 10,000 linear graphs on eight single-slot workers. Each step
took 1 ms of virtual time. Ten steps per graph, arriving 1.25 ms apart,
took 0.24 s wall time. At 100 steps per graph and 12.5 ms between arrivals,
the million-attempt study took 1.32 s and peaked at about 473 MiB resident
with `GOMEMLIMIT=2GiB`. Both completed all runs. An unchanged candidate
shares its baseline pass. Parameter sweeps and Monte Carlo trials require
additional passes; live graph width and backlog affect memory use.

For disabled recording, eight pairs compared `bcdc9ca` with the simulation
build, pinned to separate cores swapped each pair, `GOMAXPROCS=1`. Each
coordinator had a fresh SQLite database on tmpfs. After eight warm-ups,
the client submitted 60 one-step `sha256` runs serially over an existing
HTTP connection, waiting for each terminal notification. No recording
tables appeared. Median elapsed time per run was 6.670 ms before and
6.671 ms after. Median within-pair change was −0.38%, with individual
pairs from −1.44% to +2.27%. This check did not resolve a consistent
slowdown below the noise of the trial.

The same six-pair orchestration method as milestone 19 gave paired
median changes of +0.14% for compilation, +0.11% for startup, +0.84%
for 100 sequential steps and −2.43% for 1,000 parallel steps. Median
allocation counts differed by at most one. The stripped native binary
grew from 30,712,071 to 31,318,279 bytes (+592 KiB).

Chromium exercised a 30-run history in the embedded dashboard at 1440,
390 and 320 pixels: save and reload, submit, inspect and filter a trace,
step and play, jump to a fault, view bottlenecks, sweep and recovery,
then edit and compare with the prior candidate. Go race tests, vet,
module consistency, 121 TypeScript tests, the packed SDK consumer and
the dashboard build passed. The offline self-build matched the direct
build byte for byte for both the 31,187,104-byte static Linux amd64
executable and the SDK tarball.

## Milestone 26: Scale, performance and efficiency

The [comparison runner](cmd/bench) builds the working tree and
an optional trusted Git revision in separate test binaries. The local
profile runs 14 suites. The large profile is opt-in. See the [measurements
and limits](scale.md) for before/after results, resource costs
and mixed-load checks.

- Replay and inspection reserve space from recorded invocation counts.
  Nodes still enter the trace in journal order, with the usual validation.
  The append fence checks for an empty journal on creation and the latest
  sequence on continuation, in the insert itself.
- Whenever a better candidate is already available, the scheduler can skip
  the rest of a blocked run if its head loses, no batch has aged and the
  head has seen fewer than eight grants. Otherwise it checks for backfill
  and protection as usual. The final pass still counts every blocked ticket.
- Status filters skip known incompatible outcomes before joining event
  headers. Legacy runs still use journal evidence. Insights decodes compact
  integer samples in one allocation per array and keeps every timing for
  exact nearest-rank percentiles. Existing projections remain readable.
- A detail window bounds the preview query by the first and last relevant
  event, including inherited commands and terminal errors. The service
  validates the entire trace and checks hashes before exposing values.

## Milestone 27: Dashboard checks

The stripped Linux amd64 executable served all 39 built files byte for
byte on loopback in standalone and coordinator modes. Chromium exercised
the embedded UI against SQLite histories, including an empty database,
sign-in, live log grant and revocation, launch, cancellation, signals,
recovery, artifact download, child navigation, fleet operations, analysis
and simulation. A ready submission resumed; an outstanding authorization
with no repeat budget showed an unknown outcome and no resume action.
With detail and log responses delayed by 750 ms, output appeared during
execution and all 36 numbered messages arrived once.

Chromium, Firefox and WebKit exercised step selection, keyboard navigation,
mobile layouts, the command palette and dark mode. Chromium checks covered
15 routes at 1,340, 390 and 320 pixels. Automated axe checks found no
WCAG 2.0/2.1 A or AA violations on the tested views, including the mobile
drawer and run finder. These were browser checks on Linux.

For comparison with the production UI at `c1393a5`, each build used the
same local histories and seven fresh Chromium contexts per case. Graph
readiness includes fonts and two animation frames after selection. Both
large-run views opened on invocation 2 to compare the same 199 visible
nodes. Without a deep link the new view found failure 225 on the next
page. The log test supplied 12,000 synthetic records to the run-wide tab
and searched for a unique marker in the final record.

| Median time | Before | After |
| --- | ---: | ---: |
| Open an eight-node graph | 161 ms | 145 ms |
| Open the first large-run page | 193 ms | 177 ms |
| Select a graph node, through the next frame | 16.6 ms | 16.7 ms |
| Open run logs and display the last record | 917 ms | 100 ms |
| Filter logs to the final record | 147 ms | 49 ms |

The log view mounted 200 rows instead of 12,000. A separate export
contained all 1,100 matches for a stream and text filter. Entry JavaScript
grew from 242,466 to 253,889 bytes and entry CSS from 29,875 to 53,355
bytes. Total uncompressed dashboard assets grew from 624,449 to 745,781
bytes. The stripped binary grew from 32,399,623 to 32,522,503 bytes
(120 KiB). The Go race suite, vet, module checks, 142 TypeScript tests
and production dashboard build passed.

## Milestone 27.1: Account and administration checks

The stripped Linux amd64 executable served all 45 files byte for byte in
standalone, local sign-in and token-protected modes. Chromium, Firefox
and WebKit exercised setup, account navigation and administration on Linux.
A local OpenID Connect test provider completed discovery, the PKCE exchange,
signed ID token verification and browser sign-in. A separate recovery check
reset the local administrator's password with the operator token, then
verified CLI login, `whoami` and logout without the token.

Live checks covered role assignment at creation, team inheritance, service
tokens, pinned execution boundaries, password changes and credential
revocation. Removing administration rights closed the active directory
and removed its commands; disabling the account returned the browser to
sign-in. Removing an agent grant cleared the scoped agent list.

Chromium checked 16 views at 1,340, 390 and 320 pixels. Automated axe
checks at the widest and narrowest sizes reported no WCAG 2.0/2.1 A or AA
violations on the tested views. A synthetic directory of 20,000 accounts,
credentials and grants rendered at most 20 rows per management table.
Searching for the last account took 48 ms in one local Chromium trial,
including Playwright interaction but excluding the initial download.
Uncompressed assets grew from 745,781 to 807,219 bytes. The stripped binary
grew from 32,522,503 to 32,620,807 bytes (+96 KiB).

## Milestone 27.2: Distributed playground

The [playground](../examples/playground/README.md) runs the ordinary binary
in separate coordinator and agent processes. Node owns process lifetime
and provisioning. A private Unix socket doubles as the launcher lock.
The launcher binds only to loopback, uses per-worker credentials and
issues grants before publishing the four self-contained TypeScript
projects. By default it launches eight runs through the public API on
first install. `--quiet` skips these launches and pauses the demo's
timers and completion triggers through the same controls as the dashboard.
Resuming checks the saved trigger versions to preserve operator changes.
Timers, completion triggers, typed events and manual launches then build
real history. The portable simulation input stays outside that history.

On Linux, two one-minute windows starting half a second after the first
launch gave these counts. The initial eight launches are excluded from
arrivals, but their completions count when they fall inside the window.
Terminal counts include controlled failures. These are short local
observations of the example, not engine throughput limits.

| Profile | Initial agents | New runs by minute | Terminal runs by minute |
| --- | ---: | --- | --- |
| Quick | 4 | 19, 23 | 23, 23 |
| Standard | 8 | 16, 20 | 15, 19 |
| Busy | 16 | 72, 77 | 66, 79 |
| Chaos | 8 | 15, 20 | 15, 19 |

Standard transcodes arrived 119.95 seconds apart. The first command held
`media-01` for 180.07 seconds. A second worker took the queued attempt
before the first finished. In quick mode the first four attempts waited
0, 6.1, 12.1 and 18.2 seconds. Scaling from one encoder to two at 69
seconds cleared two queued attempts while arrivals continued; by 126
seconds one encoder was idle. In busy mode running commands at three
times normal speed kept the two-run background queue from becoming
the main bottleneck during the sample.

Live checks covered scoped logins and denials, approval by a release
operator, canary rollback, artifact downloads, backup checksums, retries,
command timeouts, critical priority, a 500-partition run, worker loss
and repeat, queue holds across restart and simulations from recorded
history. Chromium exercised the embedded dashboard and downloaded the
sales report. The opt-in smoke test uses a separate temporary checkout
of the example so it can run alongside an existing playground.

## Milestone 28: Production qualification

The [qualification runner](cmd/qualify) owns the build, temporary
directory, deadlines and disposable Docker resources. It supplies explicit
test credentials and a candidate executable to [release drills](qualification).
The CLI has no qualification mode. An ordinary Go test run skips the
external fixtures; during qualification, any missing or skipped required
case fails the selected profile.

Release drills use public commands and HTTP endpoints. Separate Go tests
control the exact order of events at failure boundaries: disconnect a
PostgreSQL writer before commit, delay delivery of a successful worker
receipt until cancellation reaches the worker, lose acknowledgments and
exercise rollback under storage pressure. This makes the uncertain
intervals repeatable without production fault switches.

The runner retains control of shared storage while the fleet test stops
its peers. A private Unix socket lets the test request one restore and
wait for confirmation before restarting. The full profiles also repeat
the release self-build, exercise a compatible standalone rollback, compare
against a trusted revision and run the bounded restart workload. See the
[profile coverage and limits](qualification/README.md) before
using a result for a deployment decision.

## Acceptance scenarios

Use these five scenarios as acceptance criteria:

| Scenario | Observable behavior |
| --- | --- |
| Hello world | Constructing a notification sends nothing; awaiting the same handle twice sends once in a failure-free run. |
| Linux kernel | Two builds share one checkout but use independent configurations and produce distinct boot images. |
| CI/CD | Both failed checks are visible in collect mode; neither failure permits publication. |
| External review | Early messages survive restart; advancing virtual time by 48 hours expires an unanswered request without deployment. |
| Large dataset | A bounded map pulls partitions as capacity frees up; restart from a recorded manifest and checkpoint counts each partition once in the aggregate. |

## Open design questions

- Can lint follow library wrappers without warning on intentionally
  undemanded branches?
- Which orchestration restrictions can tooling enforce, and which require an
  isolated runtime for deterministic replay?
- At what point should checkpointing replace replaying a large partition history?
