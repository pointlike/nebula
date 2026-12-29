# Production qualification

Run from the root of a trusted Nebula checkout. The default is **smoke**.
It builds the dashboard and CLI, starts two coordinators and agents, and
exercises a disposable PostgreSQL database and S3-compatible bucket. A pass
applies to the selected profile and the recorded build.

## Prepare a host

Use Unix with a local Docker Engine (Unix socket, Linux containers), Go
1.26+, Node.js 22.18+, npm, Git, `sh`, `cmp`, `cat` and `tar`. Use a short, private,
executable `TMPDIR` with room for builds. A cold checkout also needs its
locked Node dependencies and Go modules, or access to their registries.

The only service images are the following. Cache them explicitly; the
runner uses `--pull=never` and fails if a service is unavailable.

```sh
docker pull postgres:16-alpine
docker pull chrislusf/seaweedfs:4.48
npm run qualify
```

For machine-readable output, use npm's silent mode. Write results outside
the checkout so they don't change the source status.

```sh
npm run --silent qualify -- --json > "$HOME/nebula-smoke.json" 2> "$HOME/nebula-smoke.log"
```

The runner uses fresh credentials, loopback ports and directories. No
Playground, running deployment, existing database or user bucket is needed.
Child tests get private home and configuration paths. The Go and npm build
caches and the usual generated dashboard assets are reused. Only trusted
fixtures run on the host. Docker administrators can see container environment
values; use an isolated runner.

PostgreSQL has a 1 GiB memory cap and 640 MiB data tmpfs per container.
SeaweedFS has a 1.5 GiB cap and 1 GiB data tmpfs, including both copies
during restore. Leave additional space for the host, builds and caches.
The runner removes its containers and scratch tree on normal exit, failure
and handled interruption. After a host crash or `SIGKILL`, inspect
`docker ps -a --filter label=nebula.qualification` and the matching
`nebula-qualify-*` directory before removing any abandoned resources.

## Select a profile

| Profile | Real CLI burst: short runs / readers | Restart workload | Overall deadline |
|---|---:|---:|---:|
| `smoke` (default) | 6 / 2 | 3 seconds | 3 minutes |
| `standard` | 12 / 4 | 10 minutes | 40 minutes |
| `extended` | 20 / 6 | 90 minutes | 2 hours 15 minutes |
| `soak` | 32 / 8 | 24 hours | 25 hours |

The deadline includes compilation. Allow additional time for cleanup.
Reserve the longer profiles for dedicated hosts. Only the bounded
[restart workload](../stability.md) runs for the duration in column three.
The fleet runs once and is removed before the benchmark and stability
phases. A failed earlier check prevents the extended stability run.

```sh
# Dedicated release host
npm run --silent qualify -- --profile standard --json > "$HOME/nebula-standard.json"
```

## What the checks prove

- **Build.** Smoke rebuilds the embedded dashboard and compares SHA-256
  hashes of two CLI builds using the release flags and the same Go cache.
  It checks the binary's manifest against the source.
- **Fleet.** A TLS endpoint routes to the elected writer. Two authenticated
  agents run work against remote storage. A coordinator is killed during
  active work. Check promotion, accepted submissions, the observable effect,
  artifact contents and drained reservations. A separate endpoint test
  verifies real S3 multipart, conditional writes and deletes.
- **Shared restore.** Hold a run at an approval gate after publication,
  drain workers and stop all peers. Reload a database dump into a fresh
  database and restore a cold SeaweedFS snapshot. Restore the agent state,
  discard caches and restart with new certificates and tokens. Verify old
  exports, submit the approval twice, finish with the original artifact
  and check fresh work. Both storage endpoints remain on the same host.
- **Workloads.** The [site build](testdata/workload/sites.ts) fans out
  through two levels of child runs. Check four cold renders, four warm
  hits and exactly two renders after editing one site, then export and
  compare every page. Desktop and mobile are output variants on one host.
  The live traffic test holds one command open while short jobs contend
  for a permit and authenticated clients read history, detail and logs.
  Check job results, queue timestamps, log cursors and an empty scheduler.
- **Lifecycle.** Pin a [waiting release](testdata/workload/release.ts),
  back it up, move the original storage aside and restore into empty paths.
  Run `doctor` and `verify`, change the source, submit an approval twice
  and check one publication from the original bundle. Preview and apply
  retention after the five-second activity grace, compact and replay.
- **Access.** Compare a browser session, a service account and an
  administrator on two projects. Check individual grants for logs, artifacts
  and previews, revocation, logout and audit attribution. A fixture handler
  writes a synthetic secret to stderr. Check the coordinator output and HTTP
  responses for the canary. These checks cover the embedded dashboard shell
  and APIs; they do not measure browser rendering.
- **Faults.** The [selected integration tests](../cmd/qualify/suites.go)
  control receipt delivery, disconnect and cancellation order, exercise
  schedule and hook deduplication, and verify scheduler fairness. A real
  PostgreSQL connection is closed before commit and the pool reconnects.
  SQLite page limits, a bounded backup writer and a fixture S3 server
  exercise capacity and publication failures without filling the host disk.
  The tests check durable outcomes, including explicit uncertainty when a
  worker receipt is corrupt.

### Additional checks outside smoke

The [release script](../../scripts/release.mjs) independently bootstraps
the CLI and SDK, builds them again through Nebula, compares bytes and
checks a fresh installation. The standard, extended and soak profiles
also require a synchronous PostgreSQL standby with verified WAL flush
and replay. They add stale-leader, maintenance, recovery, scoped execution
and rotation tests and exercise the shared restore with replication active.

`--baseline` selects a **trusted local Git commit** for both the performance
control and the default prior executable. The default is Milestone 26
(`5172364`); shallow clones need that commit or an explicit alternative.
The prior build embeds the current dashboard and carries a `prior-<commit>`
version label so operators can distinguish the builds even when their
runtime code is identical. To check a specific compatible release, supply
`--prior /absolute/path/to/nebula` as well. The runner executes this file.
It requires overlapping protocols, matching history and storage epochs
and different CLI bytes. The prior CLI creates the waiting release and
later restores and replays the candidate's completed backup. This tests
a specific build pair and workflow. No general migration or downgrade
guarantee follows.

## Read the result

Exit zero requires all mandatory checks to pass. Missing results,
skipped subtests, failed provisioning, cleanup failures, timeouts and
budget violations fail qualification. JSON includes the Git revision
and dirty flag, toolchain, build hashes, profile, per-check timings,
passed test names, numeric observations, failure locations when available
and a reproduction command. Preserve the same working tree and prior binary
when reproducing. Stderr records phase progress. Raw subprocess output is
excluded because it can contain credentials or signed URLs.

The [performance gate](../cmd/qualify/performance.go) uses the local
[benchmark runner](../README.md) at `GOMAXPROCS=2`. Smoke takes one
sample. Require one page read per event burst, log tail at most 50 ms
and mixed eight-reader p95s of at most 100 ms for history, 200 ms for
detail and 50 ms for logs. The report also includes priority-grant time
and throughput. The separate real CLI burst reports submission-to-reply
latency, queue time and dashboard visit p95. Small samples are useful for
spotting gross changes; they do not establish service-level objectives.

Full profiles alternate five samples of five operations per version,
include history, Insights and dashboard benchmarks, and reject a median
`ns/op` increase over 25% for any selected workload. They also require
passing-history reads within 100 ms and Insights exploration and comparison
within 500 ms. Run on a quiet, stable host and investigate variance with
the [raw benchmark command](../README.md#compare-builds). See the
[scale measurements](../scale.md) for workload sizes and known limits.

Resource checks include heap, goroutines, Linux file descriptors, maximum
database and WAL sizes and recovery latency. A restart cycle must resume
two workflows, replay without new effects and release its reservations.
The stability harness rejects growth above 32 MiB retained heap, eight
goroutines or eight descriptors over the first cycle. Reported Linux peak
RSS covers benchmark subprocesses, including setup and teardown.

Before rollout, repeat the [deployment checks](../../deploy/README.md#verify-and-recover-service)
on the target network and storage. Loopback with volatile volumes cannot
establish disk durability, database failover across hosts, actual
multi-architecture execution or sustained capacity of a production fleet.

## Recorded smoke run

On 2026-12-29, Linux amd64 with Go 1.27.4 and a tmpfs scratch directory,
the working tree based on `5172364` passed 21 checks (35 named Go tests)
in 42.85 seconds. This single run used one PostgreSQL 16 primary. It
did not exercise the longer profiles.

| Observation | Result |
|---|---:|
| Leader kill to standby promotion | 4.85 s |
| Leader kill to both accepted runs verified | 6.82 s |
| Stopped checkpoint through restored and fresh work | 3.99 s |
| Short-job queue p95, six jobs | 20.21 ms |
| Dashboard visit p95, two readers | 16.52 ms |
| Restart cycles / workflow resumes / scheduler grants | 11 / 22 / 121 |

The shared restore measurement starts after the peers have stopped.
It includes copying agent state, restoring the database and bucket,
restarting the fleet, confirming the old credential is rejected,
resuming the pending review and verifying the new run.
