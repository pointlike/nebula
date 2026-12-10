# Nebula architecture

**Status:** Proposed design. The TypeScript examples illustrate the intended API.

Nebula should make a notification as simple as `await notify(message)` and let a
kernel build share gigabytes of source without copying them through the scheduler.
The same rule serves both cases: **pipeline code describes dependencies, the
runtime decides when work runs, and executors perform the work.**

## A pipeline from the author's perspective

```ts
const build = transform("build", buildImage)
const unit = step("unit", runUnitTests)
const integration = step("integration", runIntegrationTests)
const publish = step("publish", publishImage)

export const release = pipeline("release", async (commit: string) => {
  const image = build(commit)
  await all([unit(image), integration(image)], { failure: "collect" })
  await publish(image)
})
```

Calling `build` constructs a `Task<Image>` without starting a worker. `all`
requests both checks, which depend on the same image. Nebula resolves the build
once, then runs the checks concurrently if capacity allows. In `collect` mode,
the join waits for both checks and throws an aggregate error if either fails.
Only a successful join reaches `publish`.

This is a hybrid of data flow and ordinary control flow. Tasks describe the
dependencies known so far. Authors can `await` a result and use `if`, loops,
or helper functions to decide what to construct next. A graph in the dashboard
shows work discovered so far; it cannot predict every future branch.

## System boundaries

```mermaid
flowchart LR
    SDK["TypeScript SDK · Node.js"] -->|Commands| R["Go orchestration runtime"]
    R -->|Recorded results| SDK
    UI["CLI and Solid.js / Ark UI dashboard"] <-->|Run API| R
    R <-->|History, timers, ready work| DB[(SQLite)]
    R -->|Leased attempts| E["Executor"]
    E -->|Outcomes and log references| R
    E <-->|Files and snapshots| A[(Artifact store)]
```

| Component | Owns | Contract |
| --- | --- | --- |
| SDK | Typed callable steps, dependency discovery, deterministic control flow | Sends versioned commands and resolves handles from runtime results. |
| Runtime | Run history, scheduling, retries, cache decisions, cancellation and recovery | Persists decisions and dispatches eligible attempts. |
| Executor | One attempt's environment, resource limits, processes, logs and cleanup | Reports an outcome for the assigned attempt. Never retries a business operation on its own. |
| CLI and dashboard | Starting and inspecting runs, requesting cancellation | Use the same API. Read state derived from history rather than modifying the queue. |

These are logical boundaries. Initially one Go program can host the API,
scheduler, SQLite store and local process executor. A disposable Node.js process
runs orchestration code. For TypeScript steps, the executor starts a separate
handler process with the capabilities that step needs.

The local SDK transport uses versioned JSON-RPC over stdio. Reserve stdout for
protocol frames and route diagnostics to stderr. Messages carry values, handler
identifiers and artifact references; never send closures or a live process.
The SDK can multiplex pending requests by ID, so a slow step need not block an
independent one.

## Task semantics

- **Demand starts work.** Awaiting a task, joining it, or resolving a dependent
  task requests execution. Discarding a handle does nothing. Diagnose discarded
  operations because an omitted `await` can otherwise silently skip a side effect.
- **A handle names one logical invocation within a run.** Two consumers of the
  same handle share its eventual result or failure, including any retries. Handles
  cannot carry an old run's result into a new run.
- **Separate calls create separate handles.** `step` describes an operation
  such as sending mail. Awaiting two calls with equal inputs requests two sends.
  `transform` declares a computation whose output may be reused across invocations
  when its full cache key matches.
- **Only orchestration can schedule more work.** Pipeline code uses tasks,
  recorded time, timers and events. Step handlers use capabilities such as HTTP,
  secrets, process execution and filesystems. Direct I/O in orchestration would
  make replay unsafe.

The proposed `Task<T>` implements `PromiseLike<T>` for native `await`. JavaScript
also resolves thenables returned by `async` functions. Use a synchronous helper
to return a lazy task directly:

```ts
function plan(commit: string) { return build(commit) }          // Task<Image>
async function resolve(commit: string) { return build(commit) } // Promise<Image>
```

Keep runtime bindings scoped to the current run. A process-global mutable
runtime would let concurrent tests or pipelines accidentally share work.

## From command to recorded result

The runtime distinguishes a **command** (a request), an **event** (a fact already
accepted), and an **attempt** (physical work a worker may perform).

| Identity | Example | Lifetime |
| --- | --- | --- |
| Definition | `release@sha256:…` | Immutable bundle of orchestration code, handlers and dependencies |
| Run | `run-42` | One execution pinned to that bundle, input and resolved profile |
| Invocation | `run-42/3` | One logical operation, stable through replay and retries |
| Attempt | `run-42/3/2` | One dispatch, with a lease token that expires or is revoked |
| Cache key | `sha256:…` | Equivalent transformation inputs within a cache namespace |

For the release example:

1. The SDK walks the requested graph in deterministic order and assigns each
   distinct handle an invocation ID, independent of which worker finishes first.
   It submits the handler, inputs and dependency IDs for each invocation.
2. The runtime validates the request against the current history version. In one
   transaction, append scheduling events and enqueue ready work. A repeated request
   with the same ID and payload observes the existing decision.
3. An executor claims the build attempt, materializes its inputs and runs the
   handler. It stores the image before returning its immutable reference.
4. The runtime accepts a completion only for the current lease. It records the
   result and makes both checks runnable atomically. Duplicate or stale reports
   cannot advance the run twice.
5. After both checks succeed, the SDK resumes and requests publication. A failed
   check instead returns a recorded failure to the author.

Keep decisions testable as pure functions: `decide(state, command)` produces
events and `apply(state, event)` updates state. Storage adapters handle
transactions; the scheduler handles dispatch. The append-only history is
authoritative. Run summaries, graphs and timelines can be rebuilt from it.

### Failure, retries and cancellation

The runtime classifies failures and applies retry limits, deadlines and backoff.
A retry keeps the invocation ID and gets a new attempt ID. **At-least-once task
delivery can repeat a side effect.** For example, a worker can publish an image
and crash before the runtime records success. A lease check prevents a stale
completion from changing history, but cannot prevent a second publication.
Pass the invocation ID as an idempotency key where the external service supports
it. If an effect is ambiguous and cannot be deduplicated, surface that outcome
instead of retrying automatically.

`fail-fast` stops scheduling pending siblings and requests cancellation of active
siblings. `collect` lets independent branches finish. A shared dependency stays
alive while another consumer still needs it. Cancellation is cooperative and
cannot undo a completed external effect.

### Replay and long waits

```ts
await requestApproval(releaseId)
const answer = await ctx.waitFor("approval", { key: releaseId, timeout: "48h" })
if (answer === "approved") await deploy(releaseId)
```

Persist incoming decisions in an inbox keyed by run and request, including ones
that arrive before the wait is registered. Record a timer deadline and let the
orchestration process exit. The first accepted decision or timeout closes the
wait in a transaction. Late or duplicate messages cannot trigger deployment.

On resume, rerun the pinned orchestration code against ordered history. Resolve
completed commands from recorded results, reattach to outstanding work and
schedule only new commands. Check each command's identity, handler and inputs.
If they diverge, stop with the first mismatch rather than executing changed
code against old history. Time, randomness and externally observed ordering must
come from recorded runtime decisions. A **rerun** instead starts a new run.

## Data, workspaces and caching

| Data | Representation | Ownership |
| --- | --- | --- |
| Small value | Versioned, serializable payload | Stored in history |
| File, directory or blob | Immutable reference with kind, digest and size | Artifact store; executors verify contents |
| Workspace | Scoped, mutable directory on a worker | Executor; snapshot selected outputs before cleanup |

For a kernel build, both variants can depend on one immutable checkout:

```ts
const source = checkout("v6.12")
await all([compile(source, "debug"), compile(source, "release")])
```

Each compilation opens a private writable view of `source`. It can edit
`.config`, run `make` and snapshot `bzImage` without affecting the other build.
Start with a directory copy. Reflinks or OverlayFS can reduce copying without
changing the contract. On failure, discard the view. A later shared workspace
scope would require worker affinity, serialized mutations and recovery from a
snapshot or a clean rebuild of the scope.

**Replay and caching solve different problems.** Replay asks whether this exact
invocation already finished. A cache lookup asks whether a *different*
invocation produced a reusable result. Only transformations opt into the latter.

Compute a transformation key from the handler and dependency digests, canonical
input values, artifact digests, toolchain or image digest, target platform and
declared environment inputs. Resolve mutable source tags to immutable content
before caching downstream builds. If relevant inputs cannot be pinned, skip
reuse. Scope entries by project, verify referenced artifacts still exist, and
record hit or miss reasons for inspection.

Keep artifacts referenced by resumable runs even if their cache entries expire.
A missing cached output is a cache miss. A missing recorded output required to
resume a run is a recovery error: never silently repeat the producing operation.

## Delivery and verification

**First milestone:** run one typed pipeline locally from a Go CLI, persist its
step results in SQLite and inspect them in a Solid.js dashboard with Ark UI.
Use local processes and filesystem artifacts. Start with the shared-build CI
example: show one build, two independent checks and a publish gated on both.

**Next:** add crash recovery, durable timers and the event inbox. Exercise the
same scheduling decisions with an in-memory store, a virtual clock and injected
step outcomes. In a real process and SQLite test, stop the runtime after it
commits the build result but before the SDK receives it. Restarting must resume
both checks without dispatching a second build.

**Later:** support container and remote executors, PostgreSQL coordination and
S3-compatible artifact storage behind the same contracts. Profiles bind resources
and secret providers to environments. The deployment bundle pins executable code;
workers resolve secret references at execution time.

Use these five scenarios as acceptance criteria:

| Scenario | Observable behavior |
| --- | --- |
| Hello world | Constructing a notification sends nothing; awaiting the same handle twice sends once in a failure-free run. |
| Linux kernel | Two builds share one checkout but see independent configurations and produce separate artifacts. |
| CI/CD | Both failed checks are visible in collect mode; neither failure permits publication. |
| Approval | Early decisions survive restart; advancing virtual time by 48 hours expires an unanswered request without deployment. |
| Large dataset | A bounded map pulls partitions as capacity frees up; restart from a recorded manifest and checkpoint counts each partition once in the aggregate. |

### Open design questions

- Is native `await` worth implicit thenable resolution in async helpers, or
  should task execution always require an explicit resolver?
- Which orchestration restrictions can tooling enforce, and which require an
  isolated runtime for deterministic replay?
- At what point should checkpointing replace replaying a large partition history?
