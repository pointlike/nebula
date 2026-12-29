# Artifacts and storage

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Storage and retention](../operations/storage.md)

How workers share immutable inputs, isolate mutable files and reclaim unused data.

## Data, workspaces and caching

| Data | Representation | Ownership |
| --- | --- | --- |
| Small value | Versioned, serializable payload | Stored in a recovery checkpoint referenced by history |
| File, directory or blob | Immutable reference with kind, digest and size | Artifact store; executors verify contents |
| Workspace | Scoped, mutable directory on a worker | Executor; snapshot selected outputs before cleanup |

### Local process steps

The [build pipeline](../../examples/build.ts) runs two configurations of a small C
project from a shared source snapshot:

```ts
import { exec, snapshot } from "@nebula/sdk/build"

const tree = snapshot(".")
const compile = (mode: string) => exec(`build-${mode}`, {
  input: tree,
  argv: ["make", `MODE=${mode}`],
  outputs: ["bin/hello"],
  cache: { tools: ["cc"] },
})
await all([compile("debug"), compile("release")])
```

The [build helpers](../../internal/orchestration/build.ts) share the core task
resolver. The `snapshot` handler receives a JSON string: a directory
relative to the `--allow-read` root, here `"."`. The directory's contents
become the root of the tree.
Both named invocations target the same `exec` handler. These commands have
no environment and require the host grant `--allow-exec`.
Invocation names and handler identities are both checked during replay.

1. The [artifact store](../../internal/artifact/store.go) streams a sorted tree into
   an uncompressed tar archive while hashing it. Normalized headers preserve
   names, regular file contents, executable bits and directories. Symlinks and
   special files are unsupported. The store reuses a verified existing object
   or syncs and atomically renames the new archive under its SHA-256 digest.
   Concurrent identical snapshots share one object. The reference contains
   `kind`, `digest` and archive `size`.
2. For standalone `exec`, the [local runner](../../internal/local/runner.go) creates
   a workspace per attempt and verifies the input as it extracts it. No writable
   files are shared. The child receives a literal argument vector, the host `PATH`, private
   `HOME` and `TMPDIR` and any requested environment variables. Its streams go to
   stderr. This is host execution with the user's permissions.
3. After a successful exit, the runner snapshots only the declared paths. A
   missing output fails the step. With no outputs the result is `null`. On
   success, failure and cancellation the runner removes the workspace before
   returning. On Unix cancellation targets the build's process group. A hard
   crash can leave temporary directories for future garbage collection.
4. `nebula export` restores a verified tree into a new directory. A missing or
   corrupt artifact is a recovery error. It never triggers a silent rebuild.

### Portable execution environments

The [SDK](../../internal/orchestration/environment.ts) creates immutable plain-data
requests with a name, image and network mode. A pipeline can import or
construct these values without a registry or project file. The
[discovery VM](../../internal/orchestration/environment_list.go) collects
module-level declarations through a temporary hook. It has no execution
handlers. The [simulator](../../sdk/testing.ts) applies replacements in a single
run, exposing requested and effective values to mocks. Both adapters keep
the request alongside scheduling metadata, outside the handler's JSON input.

1. **Resolve.** Only `exec` and the two workspace operations accept a
   request. Orchestration cannot supply a pin. Before admitting the first
   turn that needs a name, the owner checks the run's grants and resolves
   one [execution contract](../../internal/environment/spec.go): version, executor,
   OS, architecture, and, for containers, repository digest and network.
   The platform defaults to Linux and the owner's architecture for containers.
   An explicit `NAME=host` override instead pins a host platform and requires
   host execution permission. Missing or incompatible grants fail the turn.
2. **Pin.** The [OCI resolver](../../internal/oci/resolve.go) normalizes short
   names to Docker Hub repositories. An explicit SHA-256 reference needs
   no lookup. For tags the configured CLI inspects local metadata first.
   A matching installed image needs one unambiguous digest for that
   repository. Otherwise, on a miss or platform mismatch, the resolver reads
   registry manifest metadata for the target. An installed index digest and
   a platform-specific manifest digest are both valid pins. The runtime
   receives the exact digest and platform, never the mutable tag. Credential
   lookup and layer transfer stay with the runtime.
3. **Record and replay.** The [engine](../../internal/engine/environment.go)
   persists request and pin in `ready` before `authorized`. Replay restores
   only the recorded pin, compares the rest of the request and rebuilds the
   binding by name. Conflicting definitions or changes within a workspace
   fail. Backoff, recovery, preemption and wake-up reuse that binding. A failed
   resolution is a terminal decision; replay does not query today's registry.
4. **Place.** A run grant limits what can reach the queue, including after
   recovery. The scheduler separately checks worker capabilities, platform,
   labels, pool, capacity and affinity. Agents validate offers again before
   accepting. Both protocols reject peers that would ignore the environment
   field. Docker and Podman implement the same contract; the local CLI name
   and credentials do not enter the pin.
5. **Execute.** The [container backend](../../internal/local/container.go) uses
   `create --rm --pull=missing` and `start --attach`. It clears the image
   entrypoint and health check, mounts a private working copy at `/workspace`,
   and uses temporary `/tmp`, a read-only root, a non-root user, no Linux
   capabilities and no privilege escalation. Commands use the image's tool
   paths and explicit variables sent via stdin. Networking is off unless
   both the request and operator grants permit a bridge. Runtime CPU and
   memory limits come from the reservation; elastic CPU uses the minimum.
   The host cache and host cgroup launcher are bypassed. Setup, process,
   cleanup and artifact times are recorded without misattributing the CLI's
   CPU or memory to the workload.

Runtime errors and cancellation trigger bounded forced removal. If the
worker cannot confirm cleanup after starting a command, preemption cannot
restart it as a confirmed cancellation. A hard crash can leave a private
directory, an unstarted container or a still-running process; the runtime
auto-removes a started container on exit. As for host execution, a recovery
repeat must tolerate overlap. Use trusted runtimes, images and pipelines in
one trust domain. The isolation settings apply to the child process, not to
registry access, host handlers or the orchestration VM.

### Scoped mutable workspaces

The [workspace helper](../../internal/orchestration/workspace.ts) implements
`workspace(tree, body)` as a lazy pipeline. Its data dependency is the input
tree. Each `ws.exec` or `ws.snapshot` is an individual step; the parent
invocation identifies the scope. Only the input reference and arguments
cross the host boundary. The working directory stays local to the executor.

The [workspace executor](../../internal/local/workspace.go) materializes the tree
on the first operation. Container commands each start fresh against the same
writable directory. The [scheduler](../../internal/engine/scopes.go)
binds handlers to the scope and rejects overlapping operations. No worker
slot needs to wait for the callback to finish. On settlement the scheduler
releases the directory as soon as its last handler has returned. On early
exit it drains workers before cleaning up remaining scopes.

The callback can publish selected files with `ws.snapshot(paths)`. Later
writes cannot change that artifact. A command in a mutable workspace depends
on all prior changes to the directory, so it cannot use the standalone
`exec` cache key. Independent scopes can run concurrently against the same
input artifact.

Replay verifies recorded artifacts without creating directories or running
commands. Before extending the journal, the scheduler checks for any open
scope with a recorded operation. If one remains open after delivering the
last result, it refuses the entire next dispatch, even in unrelated branches.
A snapshot records selected files, not a checkpoint of all mutable state.
Once the callback settles, downstream work can resume from its result.

### Incremental builds

**Replay and caching solve different problems.** Replay asks whether this exact
invocation already finished. A cache lookup asks whether a *different*
invocation produced a reusable result. For local builds, `cache` declares an
output-producing `exec` to be a reusable transformation. Other commands run
normally. `snapshot(path)` reads the selected directory on each new run; changes
invalidate consumers at **whole input tree** granularity.

The [local cache](../../internal/local/cache.go) belongs to the executor. The engine
checks the `exec` grant and records the handler dispatch as usual. On a hit,
the handler returns a verified reference before creating a workspace or
launching a process. The handler's cache decision is part of the `completed`
event and the inspection trace, separate from the value seen by JavaScript.
Replay consumes the recorded outcome without consulting the index.

The SHA-256 key covers the execution contract version, absolute pipeline
directory, OS and architecture, host `PATH`, input artifact reference, ordered
argument vector, sorted environment keys and output paths, and optional
`cache.version`. It also covers resolved paths and content digests of the
program and `cache.tools`. Workspace-local tools are covered by the input
tree. Host executables are fingerprinted once per run and must stay stable
during it. An unresolved tool or overridden `PATH` bypasses reuse. The host
runner cannot discover every dependency; pin libraries, headers and other
external inputs via `version` or opt out.

Each key maps to a small JSON reference under `--artifacts DIR/cache`.
Equivalent concurrent requests within a run serialize lookup through
publication per key. Independent processes may both build a cold key; atomic
rename prevents readers from seeing a partial mapping. Only a successful
command with collected outputs and a cleaned workspace can publish a mapping.
Index writes are best effort and the entire index is disposable.

Missing or corrupt cached output causes a miss. A fresh build can repair a
damaged object only by producing bytes with the same digest. Missing or
corrupt **recorded** output stops resume; recovery never rebuilds it silently.

### Shared immutable archives

With [S3](../../internal/artifact/s3.go), the local artifact directory is a
disposable cache. The PostgreSQL journal binds to a credential-free hash of
the endpoint, region, bucket and prefix. The prefix also carries the journal's
storage identity. Without S3, shared filesystem deployments check a random
volume marker: identical paths on different hosts need not share bytes.

Agents get signed, one-minute GETs for the assigned input or 15-minute
part PUTs for one staging upload. These bearer grants remain usable until
expiry or the end of the multipart upload. Agents never receive the storage
secret, and requests to object storage use a separate HTTP client. The
[coordinator](../../internal/artifact/s3_objects.go) completes staging, streams
the bytes through SHA-256 and checks length before copying that version
into the final digest key with conditional completion. A competing writer
must have published the same verified bytes. Transfer retries can request
fresh staging grants without repeating the command. A cache validator
avoids downloading unchanged objects; verification hashes authoritative
bytes even if a cached copy exists.

[Offline collection](../../internal/maintenance/remote.go) inventories canonical
objects and marks journal roots in temporary tables before deleting anything.
It refuses unreconciled submissions and checks the ETag on each delete.
An ETag can recur when identical content is published again. To prevent a
late delete from removing newly referenced bytes, the collector commits a
promotion interlock before issuing deletes and releases it only after all
have succeeded. An ambiguous outcome requires [operator recovery](../../deploy/README.md#offline-verification-and-cleanup).

## Storage lifecycle

[Local maintenance](../../internal/maintenance) uses the instance's existing SQLite file
and artifact directory. A pass has its own single-connection SQLite handle
with file-backed temporary tables. It needs no scheduler slot or VM.
`serve` starts a cancellable loop only when a duration is configured. The
dashboard requests a report explicitly; one scan at a time per server keeps
these reads out of the live feed. Category totals measure payload bytes in a
read snapshot. File sizes and eligibility are estimates taken during the scan.

### Retire whole runs

Reports, previews and deletion use the same [history plan](../../internal/maintenance/history.go).
Keyset scans collect terminal journal tails and failed launches. Rank by
completion time and ID within each project/pipeline before excluding pins.
Check the immutable prefix for indeterminate results and match leased attempts
to committed receipts. An old heartbeat alone never makes a run terminal.
Log and preview rules can discard optional data without changing replay.

Before deletion, an immediate transaction rechecks the sequence, pins,
activity, wakeups, inboxes, leases and pending deliveries. Each writer batch
handles at most 128 runs or 4,096 journal events, except that a single larger
run stays atomic. A 2 ms gap gives waiting SQLite writers time to acquire the
lock. Cancellation or process death leaves earlier commits intact. A new
pass reconstructs the plan from what remains.

Retirement replaces history with a permanent ID reservation in `retired_runs`.
First events, admissions, leases, late logs, activity and projection writes
check that fence. `retired_receipts` preserves the exact token and agent for
acknowledging a committed remote result after its journal is gone. Journal
and checkpoint reads share a snapshot so a concurrent retirement cannot
produce half a recovery record.

### Collect files and revisions

The sweep visits files before catalog memberships before runs. A reference
released by deletion protects its target until the next pass. Revision
collection checks the current pointer, retained runs, trigger pins and the
original target of pending or replayable deliveries. It rechecks up to 64
memberships under the writer and drops a shared bundle only after its last
membership disappears. Launch admission revalidates the chosen membership
in the submission transaction.

The journal adapter extracts canonical SHA-256 references from root and
first-attempt inputs, results and signal receipts, even with previews off.
It commits `run_objects` alongside the referring record. Marking adds
independently stored inputs, source closures and fresh cache mappings to
a temporary digest set. The file plan includes only recognized store paths
and abandoned workspaces carrying the runner's marker.

Execution holds a shared directory lock across publication and result commit.
Transfers, export and backup also take shared locks. Collection needs an
exclusive lock and an owner marker bound to the database identity and both
canonical paths. Registration of a second owner or an agent permanently
marks the directory shared. Non-waiting submissions can still have outstanding
remote receipts, so they defer file collection.

Signals and publications can create roots outside the directory lock. The
first destructive sweep installs SQLite insert triggers on root tables.
Each archive unlink rechecks the root counter and schema version under the
SQLite writer. A change drops the remaining plan; unrelated heartbeats and
telemetry writes do not. Collection is disabled without Unix exclusion.

### Snapshot and restore

`VACUUM INTO` captures committed WAL contents before the artifact scan.
Objects publish before their references commit, so the snapshot can include
extra archives without missing a published dependency. A streaming backup
contains the SQLite image, digest/length/content records and a whole-file
SHA-256 checksum. Restore derives archive names from binary digests, verifies
the staged contents and publishes the database last. Deep verification uses
the replay checkpoint decoder and `engine.Inspect` without executing user
code. It also checks catalog pins and hashes each retained bundle. Memory
scales with one run's journal metadata and one delivery's private payload
or one catalog bundle, plus fixed-size copy buffers.
