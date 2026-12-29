# Nebula architecture

**Status:** The [Go CLI](cmd/nebula/main.go) runs TypeScript and JavaScript
pipelines with local or leased execution, host and container processes,
filesystem or S3 artifacts and optional SQLite or PostgreSQL history. It uses
[Sobek](https://github.com/grafana/sobek) for orchestration and a registry of
Go and [external process handlers](#process-handlers-21) for work.
Authors can import the same pipeline in a Node.js test
and substitute handlers and environments in memory.

Nebula should make a notification as simple as `await notify(message)` and let a
kernel build share gigabytes of source without copying them through the scheduler.
The same rule serves both cases: **pipeline code describes dependencies, the
runtime decides when work runs, and executors perform the work.**

## A pipeline from the author's perspective

```ts
import { all, pipeline, step } from "@nebula/sdk"

type Image = string
const build = step<string, Image>("build")
const unit = step<Image>("unit")
const integration = step<Image>("integration")
const publish = step<Image>("publish")

export default pipeline("release", async (commit: string) => {
  const image = build(commit)
  await all([unit(image), integration(image)])
  await publish(image)
})
```

Calling `build` constructs a `Task<Image>` without starting a worker. Awaiting
`all` requests both checks, which depend on the same image. Nebula resolves the
build once, then runs the checks concurrently. `all` collects both outcomes
and throws an aggregate error if either fails. Only a successful join reaches
`publish`. The [Go integration test](internal/orchestration/run_test.go) supplies
these four handlers; the CLI has its own [manifest example](examples/manifest.ts).

This is a hybrid of data flow and ordinary control flow. Tasks describe the
dependencies known so far. Authors can `await` a result and use `if`, loops,
or helper functions to decide what to construct next. A graph in the dashboard
shows work discovered so far; it cannot predict every future branch.

## System boundaries

The target architecture keeps the language adapter separate from scheduling:

```mermaid
flowchart LR
    SDK["TypeScript SDK · Sobek"] -->|Commands| R["Go engine"]
    R -->|Recorded results| SDK
    UI["CLI and Solid.js 2 dashboard"] <-->|Run API| R
    R <-->|History, timers, ready work| DB[(SQLite or PostgreSQL)]
    R -->|Leased attempts| E["Executor"]
    E -->|Outcomes and log references| R
    E <-->|Files and snapshots| A[(Filesystem or S3)]
```

| Component | Owns | Contract |
| --- | --- | --- |
| SDK | Typed callable steps, dependency discovery, deterministic control flow | Sends versioned commands and resolves handles from runtime results. |
| Runtime | Run history, scheduling, retries, cache decisions, cancellation and recovery | Persists decisions and dispatches eligible attempts. |
| Executor | One attempt's environment, resource limits, processes, logs and cleanup | Reports an outcome for the assigned attempt. Never retries a business operation on its own. |
| CLI and dashboard | Starting and inspecting runs, requesting cancellation | Use the same API. Read state derived from history rather than modifying the queue. |

### Decision: JavaScript orchestrates; registered steps do I/O

The pipeline module defines callable tasks. At run time, its default export can
await a step, inspect the result, handle a failure or decide what to request
next. A static graph alone cannot express “discover packages, then build each
one” without moving that control flow into a special scheduler operation.

| Where | Allowed work |
| --- | --- |
| Module initialization | Define tasks, constants and pure helpers. The step bridge is installed only after evaluation. |
| Pipeline body | Compute with small values, branch, loop, compose pipelines and request named steps. |
| Step handler | Use the capabilities granted by the host, including file access, commands or service clients. Return a result or failure. |

`step<Input, Output>("name")` and `step<(a: A, b: B) => Output>("name")`
are typed references. Only an entry in the run's Go registry makes a step
available. For example, `--file` installs `readText` with a path selected
by the operator. Pipeline code cannot choose another path. Separate
registries let tests substitute fixtures.

The embedded VM has no Node module loader, filesystem, network, process or
native timer APIs. We remove `Date` and `Math.random`. The SDK's `sleep`
asks the scheduler for a recorded timer. Direct I/O in orchestration would run
again on replay, possibly duplicating a write or choosing a different branch.

### Local modules and positional arguments

The compiler bundles the entry and its static imports before starting the VM.
`CompileFS` receives a filesystem and a root-relative entry name. The CLI
confines reads to the entry directory or an explicit `--module-root`. Relative
`.ts` and `.js` paths are resolved from the importing file. Symlinks and
relative paths into `node_modules` are rejected. Normalized paths identify
modules, so two imports of the same module share module-level task handles.
`Compile` still accepts an isolated source string.

The compiler supplies `@nebula/sdk`, `/steps`, `/build`, `/telemetry` and
`/events`, plus `/project` in the project configuration. It has no fallback
to Node package resolution. Neither module loading nor a `--source` grant
gives the VM a filesystem API.

Pure libraries explicitly opt in through an exact `nebula` export in
`package.json`. Resolution starts at the granted module root, never the
importer's parent packages or a global install. A package's relative imports
stay inside its own directory. Compilation captures the reachable modules
and export bindings, not the package's whole manifest, unrelated modules,
or install scripts. A published revision, remote submission or suspension
can be compiled entirely from that captured graph.

For a named standalone CLI run, the `started` commit includes a private
snapshot of the reachable modules, input and limits. Its hash is in the journal and
its bytes use the existing checkpoint, verification and retention paths.
On explicit `resume`, the CLI reloads project-local modules through the
confined root and supplies the recorded dependencies instead of looking in
the current installation. The compiler digest and normal run fingerprint
still have to match. A fresh rerun compiles entirely from the snapshot.

Step and pipeline calls have positional arguments. The resolver schedules
every direct task argument before waiting for any result. It preserves
positions even when handlers finish out of order or the same handle occurs
twice. A rejected argument blocks the consumer. Nested objects and arrays
are values, not additional graphs to traverse.

Pipeline bodies receive ordinary arguments in the VM. Step handlers receive
one JSON payload per invocation: `null` for no arguments, the value for one
argument, or an array for multiple arguments. A single array and multiple
arguments can have identical wire representations. The registered handler
defines how to decode its payload; the scheduler doesn't interpret arity.
`engine.Step` decodes one value and `engine.Step2` decodes an exact pair.
Use a raw handler for other shapes. Fixed-arity step signatures keep the
wire format and the position of mock metadata predictable.

### Process handlers (21)

The [process contract](examples/extensions/README.md) separates three
decisions: the author names a step, the operator grants a bundle, and the
scheduler chooses a matching executor. A package can publish a typed
reference through its `nebula` export without granting access to a worker.
The [SDK](internal/orchestration/durable.ts) resolves one lazy argument and
runs the input decoder before deriving scheduling metadata. The output
decoder runs after the successful effect is committed. A rejected response
fails the consuming task without retrying the effect. Both decoders run
in the VM on replay and in Node simulation.

The [loader](internal/extension) snapshots a bounded directory at startup.
The SHA-256 pin length-frames sorted relative paths and file content,
including entry types and file execute bits. The [grants](cmd/nebula/extension_grants.go)
append pins in bundle-name order to the execution definition before
deriving the resume key. This covers the entire operator profile, separate
from the application source digest. A changed implementation under the
same version cannot silently take over waiting work. The snapshot lives
in memory; recovery requires the operator to retain the bundle and its
host dependencies.

The [runner](internal/local/extension.go) starts a process per attempt.
It restores a private working copy and reuses host process cancellation,
resource controls, trace propagation and measurements. Literal argv comes
from the manifest, while stdin carries protocol 1, the logical handler,
JSON input and the invocation's idempotency key. Stderr is bounded logging.
Only one bounded UTF-8 JSON result is valid on stdout. Bad stdout and
cleanup failures after success become `invalid-result`, not ordinary exit
failures. The [conformance command](cmd/nebula/extension_check.go) validates
all cases before using the same runner. The protocol needs no persistent
process, language runtime inside the binary or executable transfer.

### Secrets and resources (22)

The [SDK](internal/orchestration/bindings.ts) keeps declarations in a
private weak map. A reference cannot be serialized as ordinary step data.
`secretFiles` and `resourceFiles` produce [logical requests](internal/binding/model.go)
sorted by environment name. Each request records that name, the binding
name and, for resources, its versioned type. The same metadata drives
placement, replay and mock assertions. Capacity reservations are separate.

The [operator configuration](internal/secrets/config.go) is read once per
host. SHA-256 pins cover logical names and source identity, including
provider aliases, bundle digests, selectors, configuration, bootstrap
variable names and timeouts. Resource pins incorporate the nested secret
pins. The execution profile includes the full sorted set of binding pins.
It excludes credential values, lease tokens, response versions and expiry.
Changing values permits rotation across a wait. Changing the source or
contract requires the original profile for recovery.

[Admission](internal/engine/admission.go) checks the execution identity's
exact `use` scopes before reporting missing bindings. The scheduler checks
again on submission and scope changes. The [authorization fence](cmd/nebula/execution_access.go)
rechecks the original principal against current policy through the durable
append. Binding scopes for that check are transient; the journal already
has the logical requests. A resource grant covers the whole resource,
including the secret files it exposes. It cannot authorize an independent
request for one of those secrets.

After authorization, the [worker](internal/local/bindings.go) prepares
the input tree and opens one [session](internal/secrets/session.go) per
attempt. It validates expansion before any lookup and resolves each
logical secret once. Only the worker handling the attempt needs the
credential sources. Each [provider operation](internal/provider/client.go)
runs a fresh, explicitly granted process with bounded private stdout and
discarded stderr. Providers are separate from step handlers. See the
[protocol and conformance guide](examples/providers/README.md#write-a-provider).

The [lease watcher](internal/secrets/lease.go) starts during acquisition.
It keeps an expiry timer armed across renewal, which must extend the
current lease before it expires. Failure cancels the attempt. Cleanup
unlinks files, joins watchers and revokes in reverse order under a shared
five-second budget, even after cancellation. A lost acquisition reply or
worker crash can leave a lease or private files behind. Issuers enforce
expiry independently; there is no durable credential store in Nebula.

The consumer receives paths outside its workspace. Containers get a
read-only mount. Mutable workspaces reject bindings. Bound `exec` skips
cache inspection and writes; process logs are suppressed. Extension
stdout is screened for raw and base64 echoes before commitment. This
reduces accidental disclosures; trusted code can still copy credentials
into outputs. A confirmed successful command followed by a publication
or cleanup error produces a definitive `invalid-result` rather than a
retryable exit.

### Checks and source locations

`nebula check` uses the ordinary bundled definition and metadata evaluator.
Only `--trigger` with `--event` requests a sample mapping. It validates local
schemas, schedules and completion edges without opening the execution store.
The [linter](internal/lint) visits each reachable source once for both
diagnostics and potential grant requirements. It uses esbuild to strip types
and Sobek's module parser to follow lexical bindings, SDK imports and immutable
aliases. It does not infer demand through arbitrary functions. The `dev`
loop uses the same diagnostics without collecting grant requirements.
Editor and CI type checking use `tsc` separately. Normal execution skips
this analysis.

The compiler emits an in-memory source map without source contents. It
ignores input map directives and decodes the generated map on the first
runtime failure with a stack. [Diagnostics](internal/orchestration/diagnostics.go)
translate native Sobek frames to original, one-based UTF-16 locations and
omit SDK and generated frames. Mapping happens after the engine records or
compares the error, so a change in line numbers cannot break replay.

### Development replay (23)

The [development adapter](internal/orchestration/dev.go) binds the same
entry, promise pump and module loader as production. Its private SDK
captures the authored stack at task construction, before `await` can
discard the caller. First demand associates that site with an invocation
ID. The normal bundle has no capture hook. [Watch mode](internal/dev/watch)
polls only the entry, imported files, relevant package manifests and
specified fixtures. A fresh VM per pass resets shared handles, cursors,
virtual time and user state. Interactive commands reuse the compiled program.

The [read-only loader](internal/history/readonly.go) reads journal events,
private checkpoints and optional input in one SQLite transaction. It uses
the recovery checkpoint verifier and validates any reconstructed input
against the exact Sobek fingerprint. A live WAL needs its existing index.
The [recording](internal/dev/recording) projects the validated trace into
declarations, requests, turn boundaries and delivery batches. It folds
joined completions together, skips physical retries and excludes sibling
outcomes drained after the root failed. The tape stays local and private.

The [driver](internal/dev/run.go) never calls `Run.Execute`. It compares
the authored graph, command digests, wait parameters, retry and recovery
policies and placement, excluding host-resolved environment pins. A batch
is usable only if the corresponding requests are still pending. The
journal stores steps, timers, signals and children in separate lists.
A dispatch mixing kinds cannot prove the original interleaving, so it
ends reuse. At the first difference the driver permanently switches to
[fixture replies](internal/dev/fixtures.go) for that pass. There is no
fallback to an agent, provider, filesystem handler or child supervisor.

The [virtual clock](internal/dev/clock.go) orders ready replies by deadline
then dispatch order and uses the engine's backoff calculation. It measures
the simulated suffix, not historical wall time. It does not model worker
capacity, run admission, concurrency permits or process duration. Use the
production scheduler in a capacity study for those questions. Development
comparison deliberately permits edited source, while recovery still checks
the exact fingerprint and journal before authorizing effects.

### How the Go CLI executes a pipeline today

1. [Compile](internal/orchestration/compile.go) bundles a `.ts` or `.js`
   project with the [embedded SDK](internal/orchestration/sdk.ts) using esbuild's
   Go API. It emits a script so the engine does not depend on Sobek's experimental
   ESM loader. Check types separately with `tsc --noEmit`.
2. [Run](internal/orchestration/run.go) creates a fresh Sobek VM and invokes
   the default export with a JSON input. A task memoizes its promise on first
   demand. A step request queues a name and a JSON payload, returning a pending
   promise to the SDK. No live JS objects cross into handlers.
3. The [engine](internal/engine/engine.go) validates the graph, grants and JSON
   inputs before dispatch. A lone command can run inline. Overlapping dispatches
   share a [FIFO queue](internal/engine/workers.go) with at most `--jobs` active
   handlers, defaulting to the pipeline's `jobs` or `max(2, GOMAXPROCS)`.
   An authorized launch override takes precedence. The VM's owning goroutine takes
   the available results together and resolves promises by invocation ID. Each
   delivery drains promise continuations, which can request new work while
   unrelated handlers are still running.
4. A successful root waits for already dispatched siblings, including after a
   `Promise.race` or a caught `Promise.all` rejection. Returning with new,
   unjoined requests fails before those commands start. An uncaught failure
   stops the queue and cancels outstanding handlers. A pending root with no
   ready or outstanding work fails as stalled. The CLI writes JSON to stdout
   and logs to stderr.

For example, `Promise.all` preserves the order of its returned array, but the
second branch can reach its next `await` first. That can change which invocation
gets the next ID. Replay follows the recorded delivery order rather than
sorting results by request ID or worker timestamps. `--jobs` limits active
handlers, not the number of tasks a pipeline can construct. TypeScript
signatures are erased and do not verify a handler's schema.

When a step ultimately fails, the promise bridge uses the recorded failure
kind, optional process exit code and attempt number. The SDK attaches the
display name to the error. `isStepError` exposes those fields to `catch` and
`settled` without parsing text. Retry decisions remain with the engine.
The same branch must run on replay without consulting the handler again.

Sobek fits a single Go binary and lets us control the host interface. This is
for trusted local code. A context deadline can interrupt running JavaScript;
Go handlers must cooperate with cancellation. There is no process or heap
isolation for untrusted code.

### Testing the same pipeline in Node.js

The [Node entry point](sdk/index.ts) and the CLI use the same [task resolver
and definitions](internal/orchestration/sdk.ts). The resolver owns lazy demand,
sharing, dependency edges and promise resolution. The host supplies the
current pipeline scope, records graph changes and handles JSON requests.
In Sobek a fresh VM owns the resolver and Go provides these hooks.
`@nebula/sdk/testing` is available only in Node.

The [test adapter](sdk/testing.ts) gives each `simulate` call a fresh resolver,
mock registry and call history. `AsyncLocalStorage` tracks the run and parent
pipeline across `await`. A [per-run weak map](sdk/runtime.ts) binds even
module-level task handles to that resolver on first demand. Reusing the same
handle across tests cannot carry a previous mock's result into the next test.

After promise continuations drain, the adapter checks all requested handlers
before invoking any of them. Missing mocks are configuration errors. Mock
failures reach the pipeline through the usual rejection path, so `catch` and
`all` behave as they do with Go handlers. The test adapter retains argument
boundaries alongside the payload, so a mock for a single array argument
receives one array. Calls record JSON snapshots of the typed `args` tuple
in dispatch order. A blocked consumer appears in the trace but has no call.

Sleeps and retries share a virtual clock scoped to the simulation. The adapter
advances to the next deadline after draining ready requests. Each call records
`attempt` and `elapsedMs` alongside the same logical invocation ID. Aborted
or timed-out mocks and JSON serialization errors are not retried.

This tests orchestration in a trusted Node process. The Go integration tests
cover the VM's import restrictions, worker limits, cancellation and SQLite
replay. Test fixtures never enter the CLI's handler registry.

## Task semantics

The CLI and SDK tests share lazy calls, per-handle memoization, callable
pipelines, explicit dependency edges and collect-mode joins.

- **Demand starts work.** Awaiting a task or resolving a dependent task requests
  execution. Even `all` is lazy. Discarding a handle does nothing. Diagnose discarded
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

Pipelines are callable too. A direct call opens a nested orchestration scope
in the same run. Only `child(pipeline, ...args)` requests a separate run.
Either way, the caller owns the work until it settles.

### Decision: lazy calls and native `await`

`Task<T>` implements `PromiseLike<T>`. Normal JavaScript resolution rules
apply: returning a task from an `async` function, `Promise.resolve(task)` and
`Promise.all([task])` all request results. Nebula's `all` and `settled`
record a join. An array preserves positions; an object preserves names.
Both use the same tasks and edges. Names belong to the result shape, not
the identity of an invocation.

| Authoring construct | Use it to | Result when called |
| --- | --- | --- |
| Synchronous helper returning a task | Compose work without executing it | `Task<T>` |
| Async helper returning a task | Resolve work and return the value | `Promise<T>` |
| Callable pipeline with an async body | Defer a whole workflow, including its control flow | `Task<T>` |

Use a nested pipeline when a result must carry a guarantee. In this example,
`verifiedImage` returns an image after both checks succeed:

```ts
const verifiedImage = pipeline("verified-image", async (commit: string) => {
  const image = build(commit)
  await all([unit(image), integration(image)])
  return await image
})

const release = pipeline("release", async (commit: string) => {
  await publish(verifiedImage(commit))
})
```

The final `await image` reuses the build result. If a check fails, `publish`
is blocked because its input failed. In the inline version above,
the failed join prevents the call to `publish` altogether. Neither invokes the
publication handler.

Plain objects can group related outputs when that fits the domain. There is no
required plan wrapper.

Keep runtime bindings scoped to the current run. A process-global mutable
runtime would let concurrent tests or pipelines accidentally share work.

### Data and control dependencies

The inline release example has these upstream IDs:

| ID | Invocation | Data inputs | Control predecessors |
| --- | --- | --- | --- |
| 1 | `release` | — | — |
| 2 | `build` | — | — |
| 3 | `unit` | 2 | — |
| 4 | `integration` | 2 | — |
| 5 | `all` | — | 3, 4 |
| 6 | `publish` | 2 | 5 |

Passing a task handle preserves a **data edge**. Awaiting a result or join
resumes a continuation with an observed outcome. Record that observation as a
**control edge** when the continuation requests new work. Constructing a handle
early does not bypass a later gate. Reusing an existing handle never retrofits
new dependencies onto work already scheduled.

The join waits for both checks. Publication is only requested on the success
path. A `catch` branch could instead request a notification after a failed
join, so a control edge denotes order, not unconditional success. Preserve
the outcome in history. Do not infer either kind of edge from timestamps or
by comparing raw values after an `await`.

The embedded SDK schedules direct task inputs before declaring their consumer.
Sobek's async context tracker and Node's `AsyncLocalStorage` restore the
pipeline and its control dependencies across promise reactions. A newly
scheduled task captures its predecessors; its result can stand in for them.
Reading an earlier result again must preserve later control
dependencies. In particular, `await all([unit(image), integration(image)])`
followed by `publish(await image)` still gates publication on both checks.
This matters even if the image bytes are unchanged: selective reruns use
the recorded edges to decide which work to repeat.

`map` and `mapSettled` start each callback with the same incoming dependencies.
Reusing a concurrency slot does not make one item depend on the previous
occupant. The collection joins completed items in input order so the next
wave can depend on one node. If `map` rejects early, work still in flight
cannot change the dependencies of the caller's recovery path.

Use `all` or `settled` for concurrent tasks. Arbitrary native promise
combinators do not describe their full causal graph to Nebula. `nebula check`
warns on recognizable task arrays passed to `Promise.all`, `allSettled`,
`race` or `any`; the native operations retain their JavaScript semantics.

## Local history and replay

The [engine](internal/engine/engine.go) takes a callback that advances the
orchestrator one turn, a registry of handlers and an optional [history
interface](internal/engine/history.go). The engine and scheduler rely only on the Go standard library.
The [journal](internal/history/) and Sobek adapters depend on the engine,
independently of each other.

Each named run is an ordered stream of events. The [trace](internal/engine/trace.go)
applies the same transitions during execution and `inspect`:

| Event | Information recorded | When it is committed |
| --- | --- | --- |
| `started` | Fingerprint of the program, input and host profile; optional private snapshot hash and rerun selection | Once per run ID |
| `ready` | Ready attempts, input hashes, scheduling options, graph changes, inherited results, wait registrations and deadlines | Before shared admission; safe to requeue |
| `authorized` | Invocation, physical attempt and agent | After acceptance and before permission to start |
| `dispatched` | New invocations, settlements, attempt IDs, input hashes, retry and recovery policies, wait registrations and deadlines | Before any handler in the dispatch can run |
| `completed` | Ordered physical outcomes or queue expirations, checkpoint hashes, timings, cache decisions and any retry deadlines | Before final results reach the VM |
| `waiting` | Earliest pending deadline in Unix microseconds | When only timers and external waits remain and the VM can exit |
| `fired` | A timer's invocation and deadline, plus a new attempt for a retry | Before resolving a sleep or starting another attempt |
| `signaled` | Invocation, receipt time and payload digest, or a timeout | Atomically with consuming a signal or closing its wait, before notifying the VM |
| `child_completed` | Ordered child outcomes, checkpoint hashes and parent invocation IDs | Atomically with consuming the child results, before resolving parent tasks |
| `advanced` | Graph changes without new commands, such as a nested pipeline settling | While other attempts are outstanding, before the next delivery |
| `finished` | Remaining graph changes and final output hash or failure, including undelivered outcomes on failure | Before returning to the caller |
| `canceled` | Cancellation or timeout, including available outcomes and commands that never started | After workers stop, or atomically when canceling a suspended run |

SQLite uses WAL with full synchronization. A single conditional insert checks
the expected sequence number and appends the event. Two processes resuming the
same prefix cannot both claim the next dispatch. No transaction stays open
while handlers run. A completion can cover a subset of a dispatch, and new
dispatches can overlap earlier ones. Unnamed runs skip storage and input hashing.

The [checkpoint adapter](internal/history/checkpoints.go) stores recovery
payloads in one row per delivery in the same transaction as the journal
entry. The journal records each result's length and SHA-256 digest so recovery
can split the row and verify every result before use. Failure text is also
checkpointed. Inspection reads the journal and optional previews without
loading checkpoints.

During early development Nebula ships a single [SDK](internal/orchestration/modules.go)
and reads the current journal format. Pipeline and project snapshots pin the
compiled bundle, including transitive imports. A changed digest fails validation.
Edits to local source that leave the bundle identical, such as a change to
an erased type, keep the same digest. For installed packages the digest also
covers the sorted, length-prefixed paths, selected exports and original
module bytes, even if the compiler eliminated some of their code.

`resume` verifies the original bundle, input and grants. Replay compares each
decision with recorded names, IDs, dependencies, settlements, timers, signal
keys, retry and recovery policies and attempt input hashes. Each `completed`
event identifies results by invocation ID and attempt number. Replay delivers
the recorded groups without calling handlers. Only new decisions are appended.
A mismatch stops the run before new effects.
The CLI pins the absolute file, source and artifact paths, process and network
grants, and sorted host overrides. It does not hash the live checkout on resume.
The host verifies recorded
artifacts before their references reach the VM. Files remain in the artifact
store.

### Selective reruns

A rerun is a new root execution. Its immutable `started` record names the
exact source attempt, the original family root, the mode and the canonical
selection. `run_attempts` indexes those links without walking an ancestor
chain. The coordinator reserves the source in the submission transaction,
before acknowledging admission; standalone execution pins it at `started`.
Retention keeps the source while the new run can still demand work from it.
Completed attempts own their replay checkpoints and artifact references.

The [planner](internal/engine/rerun_plan.go) inspects the terminal trace
and walks reverse data and control edges. A changed input invalidates a
nested pipeline's body. A changed member invalidates its enclosing result
and consumers while leaving independent siblings eligible. Failed or
incomplete work, waits, children and mutable scopes cannot supply results.
Indeterminate effects rule out selective execution.

The [engine](internal/engine/rerun.go) checks the source fingerprint and
verified checkpoints, then evaluates the original orchestration in a new VM.
It matches declarations, resolved input hashes, handlers, options, environment
pins and retry contracts. A changed branch or command stops substitution
for the remaining execution, including after a wake. A mixed `ready` event
keeps inherited command positions and their results in source delivery
order. Only the physical remainder enters scheduling and authorization.
Replay consumes the new journal's actual deliveries, including those
committed before a crash with a physical sibling still queued.

`step_inputs` stores a single private, length-delimited batch per first
dispatch, independently of optional previews. Each command's journal digest
authenticates its resolved JSON. A [diagnostic](internal/engine/diagnostic.go)
uses those inputs under a synthetic root with no pipeline continuation.
Selected commands enter normal admission independently and settle before the
root completes. Diagnostics have their own trace and logs, but never enqueue
pipeline completion triggers, including on failure before `started`.

### Interrupted attempts and idempotency (11)

An authorization may have produced an external effect even when the journal
contains no outcome. [Reconciliation](internal/engine/receipt.go) checks the
outstanding authorizations at the end of replay, before releasing new effects.
Verified receipts from siblings are committed even if another branch is
unresolved. If the prefix ends with an undelivered result, a `joined`
completion extends that delivery before the next VM turn. Replay restores
the same grouping. With the default `stop` policy, a missing outcome stops recovery
with `ErrIndeterminate`. A recorded cancellation is terminal.

`recovery: "repeat"` is an assertion by the author that a second execution is
safe, potentially while the first is still running. The engine can replace a
lost attempt once per invocation. It records the interruption and an immediate
deadline together, then uses the normal firing and placement paths. The
physical number advances; the logical invocation, input bytes and constraints
stay fixed. Replay checks the policy and the spent allowance. Neither a
recovery nor a confirmed preemption spends ordinary retries or raises the
backoff exponent. An invalid result, corrupt artifact or lost mutable scope
is not permission to repeat.

An [OS ownership lock](internal/history/owner.go) prevents a second local
process from interpreting a still-running attempt as interrupted. One lock
covers the coordinator's entire inbox; standalone runs lock only their own
ID for the active segment. Process death releases the lock. SQLite sequence
checks still fence each new decision, including the recovery and its next
authorization. Neither a heartbeat nor the existence of a lock file alone
grants ownership.

The [handler key](internal/engine/identity.go) is lowercase hex SHA-256 of
`nebula:step:v1`, the run ID and the decimal invocation ID, separated by NUL
bytes. Named local and remote handlers derive it on demand, without a new
database read or a key in the journal. Ordinary uncached commands receive
`NEBULA_IDEMPOTENCY_KEY`. Cacheable commands keep a stable environment.
External systems choose how long to retain keys and how to deduplicate
concurrent requests. [Simulation](examples/recovery.test.ts) discards the
mock result at the same boundary and exposes the same key.

### Timers, retries and wake-ups

The entry's `jobs` and `timeout` are static launch defaults. Standalone
execution reads them from the initialized VM before sizing the local tree;
the first turn reuses that VM. Remote submissions and catalog launches
resolve the defaults before admission. A portable snapshot carries the
selected limits across durable waits. A child request includes its target's
limits alongside its arguments and can only narrow the inherited budget.

The root's run policy applies `queueTimeout` to group admission and supplies
the default for each physical step. Limited ready requests use a separate
owner heap keyed by the original ready timestamp, including after recovery
and lost offers. The owner withdraws expired work and records a catchable
`queue-timeout` without an authorization or physical outcome. Both the
authorization fence and the trace reject late starts. A step's `timeout`
begins at authorization. Remote starts receive the remaining budget;
adoption retains the original deadline. Cancellation waits for the executor
to stop, and missing confirmation remains an unknown outcome.

The [scheduler](internal/engine/scheduler.go) owns a min-heap of deadlines,
ordered by invocation ID for ties. It waits for either a worker completion
or the earliest deadline. A timer never occupies a worker. A retryable
handler or process failure records its next deadline as part of the failed
attempt's completion. The original task stays pending. `fired` doubles as
the next attempt's dispatch on the fast path. For shared admission, it queues
the retry for separate authorization. Both reuse the original JSON input
and increment the attempt number. Only the final outcome resolves or rejects the SDK task.

`retry.when` filters ordinary failures by kind and process exit code before
backoff. Equal jitter samples the upper half of the capped delay in whole
milliseconds. Only jittered attempts need a seed, derived from the run ID
and invocation ID. The ordinary attempt number selects a sample; preemption
and recovery do not advance it. The trace validates the resulting deadline
without consulting a random source or wall clock during replay.

When only future timers remain, unnamed runs wait in process. Named runs
atomically record `waiting` and update an indexed wake-up row, then release
the VM. A live mutable workspace prevents suspension. Early replay returns
the existing deadline. Recorded firings take precedence over the current
clock, including in parallel branches.

The optional [wake-up service](cmd/nebula/serve.go) selects due runs for its
exact host profile. It sleeps until the earliest deadline, checking once a
second for new earlier ones. It compiles the [saved sources](internal/orchestration/portable.go)
in memory and verifies the definition, input, grants and waiting version before
starting the VM. Only command-line flags grant capabilities. Since there is no
live project directory to scope the build cache, automatic wakes bypass it.
Competing services can read the same row, but only one can commit the next
`fired`, `signaled` or `child_completed` event and remove the wake-up. A later suspension creates a new row.

### Structured child runs (17)

The [SDK](internal/orchestration/scheduling.ts) resolves direct task inputs
before sending `{target, args}`. `target` is a one-based ordinal assigned
while evaluating module-level pipeline declarations in the pinned bundle.
Registration closes before orchestration starts. Two helpers can have the
same display name. No name lookup, filesystem read or cross-project launch
is involved. A child gets its own VM and the definition fingerprint includes
depth, bundle, input and host grants. The root is at depth zero; the limit is 32.

A [child invocation](internal/engine/child.go) is a wait, with no attempt
or agent reservation. Its ID is `child-` plus lowercase hex SHA-256 of
`nebula:child:v1`, parent run ID and decimal invocation ID separated by NUL
bytes. This namespace is reserved. The [journal](internal/history/children.go)
owns three atomic transitions:

1. `ready` or `dispatched` records the request and input hash, reserving
   the child ID and private input in `child_runs`.
2. The child's terminal commit replaces the input with a checked outcome
   and advances the parent's wake. Suspension also checks ready outcomes
   in its transaction, closing the race with an early completion.
3. `child_completed` checks each outcome, checkpoints the ordered delivery
   in the parent and clears redundant private data. Replay consumes this
   checkpoint without launching a child. Artifact verification uses actual
   subtree exports; a child named `exec` cannot confer download rights.

The [coordinator](cmd/nebula/children.go) admits unowned requests from that
index. A durable submission owns each admitted child through recovery.
Siblings can share one verified compilation. Authorizations use the original
actor, execution identity, catalog scope and revision under current policy.
The child chooses its own run policy. Only root runs count toward catalog
launch statistics and publish completion events. A parent waiting solely on
children leaves a wake row with a far-future deadline and releases its VM,
run gate and capacity. Completion, cancellation or another due wait drives
the next continuation. Attached clients wait through child-only suspensions.

The [standalone supervisor](internal/orchestration/children.go) drives the
same protocol locally. Anonymous trees skip SQLite; named ones resume from
the parent and use the same per-run ownership locks as ordinary execution.
One local scheduler enforces `--jobs`, resource requests and step concurrency
groups across the tree. Descending into a child needs no worker slot, even
at `--jobs 1`. In-memory child completions wake the owner directly. While
a sibling runs, the foreground owner checks for earlier deadlines and
signals in sleeping branches. Bundles without `child` skip the supervisor
and retain the ordinary FIFO path for unconstrained steps.

Failures reject individual tasks. An uncaught parent failure or cancellation
closes unstarted requests, terminates suspended descendants and signals live
owners to stop. Retention and verification follow ownership edges as a tree.
Trigger causality and matching artifact references never imply cancellation
or retention ownership.

Run `go test ./internal/engine -bench BenchmarkExecute -benchmem` to measure
the scheduler with and without SQLite, using a preconstructed batch of 1 or 64
identity handlers. This excludes TypeScript compilation and the VM.

### Local observation and control

The [application service](internal/runs/service.go) projects history for both
`nebula inspect` and the [embedded dashboard](internal/dashboard/server.go).
It combines the engine's validated trace with live progress for outstanding
attempts only. Run and handler timestamps are Unix microseconds. Queue time
starts at readiness or fast-path dispatch, including its commit and any wait for a worker slot.
Execution time includes the handler's setup and cleanup. Pipeline and join
nodes have no physical handler duration. Input, output and error previews
are capped at 16 KiB each. Replay ignores previews and uses the original
timestamps for timer and backoff decisions.

The [recorder](internal/runs/record.go) starts after the writer's first new
commit. It associates stdout, stderr, cache messages and `log` writes with
invocation IDs and attempt numbers and batches them outside the journal. Capture stops after
1 MiB or 8,192 writes per execution. An abrupt exit can lose buffered logs.
An independent `activity` row holds a heartbeat, provisional worker
states and the cancellation request. The monitor polls every 400 ms and
refreshes the heartbeat on changes or every two seconds. After five seconds
without a heartbeat, the UI treats an active run as interrupted. A suspended
run needs no heartbeat. An interruption is an observation, never permission
to dispatch an attempt again.

`nebula ui` serves the [Solid.js 2 and Zag dashboard](web/src/main.tsx)
on loopback. Go embeds the application, lazy-loaded pages, icons and
font. `GET /api/me` returns 204 for standalone history, which opens on
the Runs list. A coordinator supplies an identity or requires sign-in.
Its overview uses the authorized history and catalog; administrators
also see a fleet snapshot. The sidebar, account menu, command search and
deep links use the same [permission-filtered routes](web/src/Navigation.tsx).
The sidebar derives projects from the authorized pipeline catalog. It shows
four at a time and renders at most 32 matches in the project picker.
[Project and phase links](web/src/navRoutes.ts) keep the selected scope
in the URL so bookmarks and browser history restore it.
Personal credentials come from `GET /api/tokens`. Administration pages
load the directory on demand with `GET /api/access` and reuse one snapshot
as the administrator moves between directory views.
The [directory controls](web/src/AdminUI.tsx) page that snapshot locally
and bound the number of mounted rows and suggestions. The server checks
each request independently.

The [history stream](web/src/history.tsx) starts with up to 50 summaries and
sends deltas until the window changes. SQLite's connection-local
`data_version` detects external commits. Reconnection starts with a
fresh snapshot. A selected run stays subscribed outside the window.
The Runs page and search reuse the first page. Filters and older pages
open a separate stream only while needed. A policy change ends the
subscription. Refreshing the session disposes protected run data even
when the user's name and journal version stay the same.

The [event handler](internal/dashboard/event_pages.go) shares one read of
the default 50-row page for at most 350 ms. The journal revision, catalog
version and full list grants must match. A heartbeat deadline can shorten
that interval. Each subscriber still samples live scheduling state, reads
any off-page selection separately and checks access before sending. Filtered
requests bypass sharing. A canceled reader cannot end another subscription.

The [Runs list](web/src/Runs.tsx) opts into global history with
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

The [pipeline catalog](web/src/pipelineHistory.ts) ranks recent launches
from the shared feed. For large catalogs it can read one additional history
window per catalog page before switching to batched per-pipeline lookups.
Duration and latest-status filters cover all matching definitions. The
recent-runs endpoint accepts up to 50 authorized keys per request.

SQLite [indexes catalog launches](internal/history/catalog_recent.go) by
project, pipeline, start time and run ID. The first open backfills existing
memberships in one savepoint. Triggers track membership, rejection and
completion, leaving ordinary event inserts alone. A lookup merges indexed
starts with starts read directly from journals for unresolved memberships.
It excludes children and diagnostics before taking 12 per pipeline, then
reads outcomes, waits and activity in the same snapshot. Deleting a
membership also deletes its index row. PostgreSQL uses the original joined
query with a lateral lookup for each key in a batch.

Run summaries keep the journal's `status` for lifecycle operations.
The [execution projection](internal/runs/execution.go) adds a display
`phase` and a bounded reason code. On the coordinator, each visible
page samples [worker activity](internal/scheduler/activity.go) in one
batch. Offers count as queued until a worker starts. An executing sibling
wins over queued work; with no executing siblings, prior execution
distinguishes a capacity wait from an initial queue. A new scheduler
session restores that fact from replay. Pipeline admission gates precede
worker placement. Durable waits carry the next wake reason in the
suspension event so list requests need no graph reads. Standalone
inspection uses journal and heartbeat evidence without a live scheduler.
The coordinator also merges the [recorder's](internal/runs/record.go)
in-memory observations into the selected trace. A step can therefore
show its actual start before the next heartbeat write. Only matching
invocation and attempt numbers can update a dispatched step.

`GET /api/runs` and `/api/events` accept `phase` for display filtering
or `status` for lifecycle filtering. Phase searches scan authorized
candidate pages until one extra match proves there is a next page.
Optional `executing` and `queued` counts describe steps. `phaseSince`
records the queue timestamp of the representative pending request.
[Run timing](internal/runs/timing.go) merges attempt intervals before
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

The [run workspace](web/src/RunView.tsx) shares one invocation ID across
Developer, Graph, Timeline, Steps and the **Step** tab in **Properties**.
The **Run** tab uses the same run snapshot. The workspace owns panel state
and uses the same content in the desktop sidebar and mobile sheet.
The URL pins an explicit selection. Otherwise the server's
[run-wide summary](internal/dashboard/detail.go) identifies an issue even
outside the current 200-invocation window.
Name searches can fetch an index without loading every preview.
The [graph](web/src/Graph.tsx) lays out nodes in topological order,
batching edges by type and highlighting the selected node's edges.

While a read is in flight, newer revisions queue one follow-up read.
Changing windows or losing access invalidates the old read. Developer
requests a [bounded tail](web/src/runOutput.ts) for the selected attempt
when authorized. It caches up to six tails by invocation and attempt,
checking the run's log cursor for freshness. Full logs and line links
switch to the journal, which supplies a cursor for incremental reads.
The workspace indexes line positions by invocation as writes arrive, so
switching steps only reads the selected step's lines. The [step console](web/src/StepConsole.tsx)
shows the result or execution details when a completed step has no logs.
The [log viewer](web/logs/LogViewer.tsx)
renders the visible rows with a small buffer on either side. Search and
export use the full set of matching lines in memory. Standalone
tree previews are JSON. Only the coordinator's authorized artifact index
supplies archive downloads; matching previews identify producers.

Cancellation signals an active writer through the activity row. For
waiting runs, cancellation competes directly with the next firing by
appending a terminal event and deleting the wake-up in one transaction.
The dashboard never executes pipeline code or resolves artifact paths.

### Observability and execution analytics (9E)

History establishes execution facts. Telemetry measures the running system,
resource accounting measures work, and Insights analyzes executions. None of
the three authorizes a step or decides whether to retry it.

**Operational measurements.** The coordinator owns one
[metrics instance](internal/telemetry/metrics.go). The
[history observer](cmd/nebula/observed_history.go) measures append latency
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
[`Scheduler.Stats`](internal/scheduler/stats.go) visits only registered
agents and configured queues. A heap tracks the oldest outstanding submission
batch, including restored queue times. Blocking reasons come from the last
scheduling pass, which can stop at a fleet-wide capacity gate. `Inspect`
remains the more expensive per-request explanation. Neither arbitrary IDs
nor user strings become labels on system metrics.

**Resource accounting.** A process attempt carries optional
[usage](internal/resource/usage.go) with its result, including in an agent's
spooled completion. Measure setup, process, artifact and cleanup wall time
separately. Read available cgroup v2 counters before deleting the group.
Fall back per counter to the child's wait result, never process-wide child
totals. The source distinguishes a measured zero from an unavailable value.
Linux process I/O counts storage blocks rather than bytes passed to `read`
or `write`; a live procfs sample covers the driver, not all descendants.
Usage data is advisory, excluded from replay decisions and command outputs.

One [sampler per agent](internal/cluster/usage.go) visits up to 32 live probes
per second in round-robin order. It reads outside the registry lock. A
remote sample uses an idle WebSocket writer and an existing opaque offer
token; the coordinator assigns the attempt identity and receipt time.
Samples expire after three heartbeat intervals. Completion and control
traffic have priority. Standalone commands collect final usage without polling.

**Insights.** [The CLI and dashboard](cmd/nebula/insights.go) share an
[analysis service](internal/insights/service.go). The background projector
uses a separate database connection and a bounded channel of completed run IDs.
A paged sweep repairs missed notifications and rebuilds missing projections.
It decodes public events outside the write transaction and inserts at most
one immutable `execution_stats` row per terminal run. The table and its
indexes are disposable; dropping the table while stopped and reopening
Insights rebuilds it. The CLI catches up before an overview. Analysis and
comparisons of individual runs read public history directly, without
recovery payloads or previews. A projection includes durations, counts and
resource totals, never application log messages or metric labels.

The [indexer](internal/insights/metrics.go) records cache decisions, retry
execution, queue-only wall time and critical-path membership while the
validated trace is in memory. A single call reuses its recorded queue total;
repeated calls retain individual measurements for percentiles. An optional
run-level field identifies projections that carry these measurements.
Reports omit incomplete totals for groups that include older projections.

The overview scans the indexed start-time window newest first. It retains
individual durations for exact nearest-rank percentiles, so memory scales
with matching samples. It returns at most 60 time buckets and 20 rows per
ranking. [Overview and Performance](internal/insights/explore.go) share a
dashboard report that qualifies each step by pipeline, retains 12 example
runs per group and returns up to 100 rows per ranking. A single scan includes
the optional preceding period, decoding only run totals for that interval.
The dashboard reuses this report across tabs, searches and sorting. The
[finding rules](internal/insights/findings.go) compare each pipeline's latest
ten decisions or successes. They keep representative run and invocation IDs
for drill-downs. Only the top 20 findings are returned. Pinning an interval
with a subset of runs requests a report scoped to that bucket. Run lists
can seek directly into the index without recomputing rankings.
[Revision comparisons](internal/insights/revisions.go) scan one pipeline
and window newest first, accumulating samples only for the two selected
revisions. Step inspectors request one invocation and a log tail limited to
128 recent batches, 512 writes and 16 KiB, under the usual log grant.

A step's attempt history includes its latest result: aggregate
either that history or the single result. CPU, storage I/O and worker time
add across attempts; peak memory is the maximum measured attempt peak.
The [critical path](internal/insights/path.go) follows settlement order with
distinct pipeline entry and exit paths. Joins, timers and signals carry dependencies
but have zero weight. A late sibling cannot extend an already-settled
pipeline's downstream path. Comparisons pair qualified names by occurrence
in first-demand order.

Coordinator gauges have a separate, lossy lifetime. Every five seconds
[one transaction](internal/history/samples.go) adds each gauge and its sample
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

**Live forecasts.** The [observer](internal/forecast/observe.go) reads an
authorized inspection before windowing. It can inspect up to four directly
awaited children under their own grants. It never schedules work, adjusts a
deadline or writes a decision to history. An analytics error can remove a
prediction without failing the inspection. Durations and Unix timestamps
are microseconds; zero remaining time means unknown.

The [profile cache](internal/forecast/profiles.go) shares one cold scan per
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
The [historical check](internal/forecast/profile_review.go) walks forward
without using overlapping runs. It reports coverage and median absolute
error. Suggest P95 plus a quarter only after five comparable successes,
all without durable suspension.

The [live calculation](internal/forecast/live.go) memoizes exits through
data, control and nested pipeline edges. Parallel paths join by maximum.
For a unique running step, measured wall time from its start to run end
already includes subsequent work, even if the VM hasn't declared it yet.
Compare that estimate with the known path rather than adding them. Model
throughput changes on the critical path, retry delays and timer deadlines.
An unresolved child or external signal suppresses the run finish. Check
running attempts against the current turn deadline; compare a whole-run
estimate only with single-turn history and no known suspension ahead.

[Capacity forecasts](internal/forecast/capacity.go) advance a
[detached scheduler](internal/scheduler/projection.go) to estimated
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
The [recorder](internal/runs/record.go) coalesces them into existing activity
heartbeats. Physical measurements belong to a specific attempt. A Unix
host command can supply them over an opt-in pipe, independent of captured
streams. Remote agents reuse the bounded sampler and offer token; coordinator
receipt time anchors the rate. Ignore late measurements, and clear the live
overlay on settlement, suspension, interruption or termination.

**Application observations.** The optional
[TypeScript module](internal/orchestration/telemetry.ts) leaves existing
bundle fingerprints intact. A lazy handle delivers once per execution
through a per-VM hook or simulator sink. The bridge enforces byte, record
and series limits. Observations belong to the owning orchestration turn
and inherit its timestamp. Replay compares the ordered records, including
canonical JSON fields. They consume no worker slots and create no graph
nodes. These are explicit public journal data even when previews are off.
Process logs use the separate bounded recorder described above.

**Export.** Prometheus and OTLP use the same
[metric families](internal/telemetry/visit.go). Application export requires
an additional opt-in and has its own 256-series cap per coordinator. The
[OTLP/HTTP JSON writer](internal/telemetry/export/otlp/export.go) queues up
to 2,048 completed spans, batches up to 256 and bounds requests to three
seconds. It drops on overload or delivery failure, with no durable outbox.
External logs contain lifecycle metadata only. Stable trace IDs derive from
run identity and start time. A new active segment after a durable sleep
shares that trace ID without keeping a span alive during the wait. Attempt
IDs include the invocation and physical attempt number. W3C links correlate
incoming requests, source receipts, deliveries and runs; command environment
propagation is separately opt-in. See the
[operator guide](README.md#inspect-performance-and-telemetry) for privacy,
thresholds, limits and flags.

### Projects, revisions and catalog launches

A project groups explicitly named entry points. Its identity is independent
of a checkout path. A pipeline is `(project, key)`; a revision is immutable;
a run is one execution. Ordinary `run` and `run --remote` do not require
registration. [Project loading](internal/project/project.go) tracks only the
manifest and the transitive static imports, using one confined root. A local
watcher and remote `publish` feed the same [catalog](internal/catalog/).
The watcher checks file identity, size and timestamps once per second and
never requests execution.

Publication compiles the complete batch before starting a write transaction.
The coordinator recompiles the exact submitted closure without a filesystem,
checks the compiler/SDK digest and evaluates declarations under an interrupt
deadline with no handler hooks. It reads [metadata](internal/orchestration/metadata.go)
from the default export without invoking the pipeline or its group selector.
The [input schema](internal/orchestration/inputs.ts) is copied and frozen at
definition time. Untyped and explicitly empty schemas remain distinct.
Objects recurse through `fields`, arrays through `items`. The SDK and Go
validators bound expansion when many items inherit large defaults. They
count Unicode code points and enforce safe integers. The SDK restricts
patterns to a portable subset; Go compiles each distinct pattern at most
once per validation. The launch and automation forms share one recursive
editor and submit ordinary JSON, including explicit `false` and zero.

The catalog deduplicates bundles by SHA-256 over the pinned snapshot and public
metadata. Revision membership is scoped to the pipeline. Current revision,
lifecycle state, runner authorization and queue/priority defaults are mutable
and versioned together. A failed publish cannot advance any entry. A valid
publish only updates entries in the batch; archiving is explicit. SSE carries
a change counter so clients need not fetch source or the full catalog for
each heartbeat.

The [launch endpoint](cmd/nebula/catalog.go) resolves a member revision,
verifies its digest and validates inputs against stored metadata without
starting a VM. Named launch grants and the optional shared runner switch
permit the current revision with operator-approved settings. Executable
source publication is independent of maintaining a pipeline's defaults.
No launch request grants host capabilities. The ordinary coordinator inbox
transaction also verifies the pipeline version and stores the revision and
private parameters for reruns. This fences concurrent edits, revocations and
disables. If initialization fails before the first event, the inbox retires
atomically with a failure projection; there is no invented replay history.
An interrupted run can resume only with its original retained submission,
matching execution profile and unchanged prefix. Unknown effects remain fenced.

### Identity and access

Standalone execution and local history inspection rely on OS file access.
The [coordinator](cmd/nebula/server.go) adds an authenticated boundary around
the same engine. A fresh loopback coordinator can trust local clients.
With `NEBULA_TOKEN` or persistent local sign-in, API requests resolve to a
named account, bootstrap administrator or optional shared runner.
Agent, webhook and source endpoints each have their own credentials.
Restricted accounts have an explicit route
set; instance-wide diagnostics, trigger administration, project configuration
and arbitrary submissions belong to administrators.

[`POST /auth/setup`](cmd/nebula/access_http.go) requires the configured
administrator token, or both a loopback connection and a loopback host
when no token is configured. The [setup transaction](internal/access/auth.go)
checks that no account exists, records the sign-in mode, creates the user,
grants `admin` at `*`, issues a browser session and writes the audit events.
The durable setup row prevents competing requests from winning. A later
account creation and its optional first grant also commit together.

The immutable policy snapshot includes the local sign-in flag. Publishing
it ends trusted access and updates execution permissions, including those
of `system:automation`. With local sign-in enabled, a policy edit must leave
an enabled password-backed user with direct or inherited administration
rights. This permits loopback restarts without a bootstrap token. Remote
listeners still require a token and TLS; configured OIDC requires a token.

[Accounts](internal/identity/) use independently salted PBKDF2-SHA256 hashes
with 600,000 iterations. The coordinator admits two concurrent password
operations separately from execution capacity. Hashing runs outside the
write lock. Self-service changes require a browser session and the current
password. The transaction rechecks the principal under the lock and revokes
all of that user's credentials with the password update. A credential is
32 random bytes; the database stores its SHA-256 digest, revocation ID, owner, purpose
and expiry. Browser sessions use HttpOnly, SameSite cookies, Secure on TLS;
bearer and cookie credentials are distinct. Mutations require an action
header. [OpenID Connect](internal/oidclogin/) uses discovery, a reusable key
cache, S256 PKCE, a nonce and one-use browser-bound state. Only the exact
verified issuer and subject of a provisioned account can start a session.

The [access service](internal/access/) compiles additive grants and direct
team memberships into immutable principal and boundary indexes. A catalog
grant applies at `*`, project or pipeline scope. Logs, previews, artifacts,
signal delivery and publication have independent bits. History queries apply
visibility before keyset pagination, search, status filtering and selected-run
lookups. Exact resources check the run's catalog association. A credential
expiry or policy version change ends the live stream, so reconnects must
authenticate and select a fresh window. Read-only connections serve credential,
attribution and audit lookups independently of the lease writer.

The submission transaction records actor, origin, execution identity and
accepted-launch audit event beside the inbox and pipeline revision. Direct
submissions execute as their administrator. Catalog launches use the caller,
or `system:automation` for triggers, unless an administrator binds a service
account to that pipeline and an exact revision. The binding transaction
checks membership and pins the revision against pruning. A new revision
cannot inherit that authority. Policy edits, credential changes and their
audit entries commit together. Audit rows age out separately from run history
using `auditRetentionDays` (90 by default); retiring a run removes its
attribution and download index.

Only successful outputs from `snapshot`, `exec` and `workspace.snapshot`
populate `run_exports`, in the same commit as the checkpoint. The engine
supplies the handler from the validated invocation, never from wire data.
This keeps artifact downloads independent of previews. Neither caller inputs
nor the conservative `run_objects` garbage-collection index confer access.

### Triggers and durable delivery

The [trigger store](internal/trigger/) sits above the run scheduler. A trigger
creates **a new run**, even when the event is another run's completion. It
doesn't consume a worker permit, resume a waiting VM or introduce a new engine
event. A project may declare triggers in `nebula.ts`. The coordinator derives
the declarations from the submitted project closure, validates targets and
static inputs, and reconciles code-owned names in the same transaction that
publishes the project's pipelines. Dashboard definitions are independent.
The mutable identity owns pause state, version and next occurrence. Immutable
configuration snapshots refer to a shared, pinned project program only when
they require a JavaScript callback.

Four producers write the same [delivery inbox](internal/trigger/delivery.go):

- One timer sleeps until the earliest `next_at` in a partial index. An edit
  wakes it. A bounded batch computes due slots outside the write transaction;
  each update compares both the configuration version and the old deadline.
  The new deadline and all selected occurrences commit together. The original
  interval anchor survives delayed processing and restarts.
- A [webhook](cmd/nebula/triggers.go) authenticates the exact request bytes
  before parsing JSON. Git adapters normalize payloads locally. Admission
  verifies that the authenticated trigger version is still active, resolves
  a member revision and records the event before replying. Concurrent retries
  with a shared key only increment a duplicate count.
- A [shared source](internal/trigger/ingest.go) accepts a versioned external
  envelope or a provider webhook. It records a receipt and fans out to active
  subscriptions of that event type. Only the shared normalized event is stored.
- A terminal journal append projects a catalog run's ID, status and end time.
  A [SQLite](internal/trigger/schema.go) or [PostgreSQL](internal/trigger/postgres.go)
  trigger matches completion subscriptions
  and inserts downstream deliveries in that transaction. This also covers
  cancellation of a sleeper and failed initialization before the first event.
  Checking the project graph on edits, including paused edges, rejects cycles.

Each delivery pins its configuration and target revision at receipt. A single
[dispatcher](cmd/nebula/automation.go) reads pending work in order, skipping
paused triggers. It evaluates filters and inputs outside the transaction,
without handlers or host grants. Static mappings need no VM. A dry run performs
the same preparation without inserting anything. Invalid or filtered events
receive a terminal diagnostic. At capacity, requests remain durable until a
slot opens. Submission uses the existing catalog launch path, including current
operator policy and the pipeline version fence. It transitions `pending` to
`submitted` **in the transaction that creates the coordinator submission and
records the run parameters**. A concurrent pause or competing admission rolls
the transaction back. A crash before commit leaves a pending request; after
commit the coordinator recovers its saved submission.

This gives one run per matched delivery within the retained deduplication
window. It says nothing about exactly-once external effects. Explicit replay
creates a fresh delivery using the old configuration, payload and revision.
Only pending work requires raw event data; retaining it for later replay is
opt-in. A periodic sweep removes expired terminal deliveries and unreachable
configuration snapshots. Run history has its own lifecycle.

### Decision: integrations publish events through a small, versioned contract

A named [source](README.md#shared-event-sources) accepts events. A **trigger**
subscribes to a source and maps matching events to a pipeline. Multiple triggers
can share one source. The [single-trigger webhook](README.md#webhooks-and-git-events)
remains available for simpler uses. There are two extension points:

| Integration | Where it runs | What the author supplies |
| --- | --- | --- |
| Pure adapter | Restricted project VM | A declarative verification policy, selected non-secret headers, a typed event decoder and routing helpers. Go verifies the original bytes before calling the decoder. |
| External producer | The user's application, script or separate service | Whatever reads the upstream system, plus a call to publish an event. The producer owns its libraries, credentials, connections, offsets and acknowledgements. |

Broker clients and protocol-specific consumers belong in independent
repositories and packages. Neither the coordinator nor an execution agent
loads them. A polling script and a long-lived subscriber use the same HTTP
contract; neither needs an agent registration, a worker slot or a run token.

#### Durable handoff (v1)

The endpoint and its write-only credential identify one source. The sender
provides a stable event ID, a type and JSON data, for example:

```json
{"id":"release-184","type":"release.published","data":{"version":"6.17"}}
```

The project defines the accepted event types and runtime validation. The
sender cannot select a pipeline, set execution policy or request host access.
The [source endpoints](cmd/nebula/sources.go) authenticate independently of
the administrator, runner and agent APIs. External envelopes with static
event types need no VM. A bounded set of fresh project VMs runs synchronous
decoders outside the writer transaction. The decoder sees only the event
and selected metadata. Its output is shared across all subscriptions.

Admission rechecks the authenticated source version and ID under the database
writer lock. The transaction records `source_events`, joins the indexed
`source_subscriptions` to the current pipeline pointers and creates a pinned
delivery per active match. `source_routes` associates those deliveries with
one payload. Admission and filtering proceed asynchronously through the existing
inbox. A subscription that fails validation cannot suppress a sibling.
Each terminal delivery transition releases one reference. The last one
returns the pending event and byte budget and clears the payload unless a
subscription requested retention. Only subscriptions that opted in can replay.

- Return a receipt only after commit. A retry of the same event ID on the same
  source returns the original receipt within retention, even after republishing.
  Reject reuse of an ID for different content. Retain the content digest with
  the receipt so deduplication can outlive the raw payload. Authenticate
  webhooks against the current source and select comparison headers from
  the receipt's pinned source configuration. Recheck both the source
  version and receipt identity inside the transaction.
- A producer acknowledges upstream only after receiving that receipt. If the
  response is lost, resend the same event with the same ID. A poller advances
  its cursor only after every event on the page has a receipt. A receipt
  confirms ingestion; pipeline completion is independent.
- Bound pending events and bytes. Signal temporary saturation with HTTP 429
  and `Retry-After`. The producer translates that into upstream flow control.
  An invalid envelope is a permanent error, distinct from a retryable failure.
  A routed signal for an admitted run awaiting its first journal event
  returns 503 with `Retry-After` and commits neither a receipt nor deliveries.

#### Packaging and testing

Use a relative import or a [package](README.md#distribute-a-pipeline-helper)
for pure adapters and a plain HTTP client or the [Node connector](sdk/connector.ts)
for producers. A package can expose a pure project entry point and a
separate executable or library for I/O. Resolve and pin the pure entry's
static closure at publication; only the external process installs client
dependencies. The typed `emit(event)` helper uses the same [public wire
contract](README.md#producer-protocol-v1) as producers in any other language.

`simulateSource` and `simulateEvent` exercise normalization and routing with
fixtures. [Producer tests](sdk/connector.test.ts) exercise lost receipts,
partial page retries and backpressure. [Ingress](cmd/nebula/sources_test.go)
and [store tests](internal/trigger/ingest_test.go) cover credentials, concurrent
duplicate IDs, revision pinning, independent fan-out, capacity and retention.

## Shared scheduling and leased execution

The [per-run engine](internal/engine/scheduler.go) owns graph transitions,
deadline heaps and the single VM goroutine. The [global scheduler](internal/scheduler/)
owns resources across all runs. Standalone runs keep the inline and local FIFO
paths until a step declares scheduling metadata. The [coordinator](cmd/nebula/coordinator.go)
shares one scheduler across submissions and timer wakes. It has an embedded
agent and can add outbound workers. One coordinator owns a fleet at a time.
SQLite uses local ownership locks. PostgreSQL allows standbys to replace
the owner without changing the execution model.

### Active-passive coordination (19)

In [shared mode](deploy/README.md), PostgreSQL holds the journal, pipeline
catalog, scheduling controls, policies, identities, delivery receipts and
attempt ledger. There is still just one scheduler. Only the ready leader
accepts application traffic. A [replica](cmd/nebula/replica.go) keeps its
listener and a small control pool across leadership changes. Each term
creates new workers, routes and database handles. Standbys refresh presence
and try to acquire leadership once a second.

1. **Elect.** The [primary](internal/postgres/election.go) owns time. A
   promotion takes a schema-specific transaction advisory lock, claims an
   expired five-second lease with a random owner and increments its epoch.
   The election record commits with that change. Renewal once a second can
   extend only the current, unexpired term. It uses a separate connection
   so even a busy scheduler can renew.
2. **Fence.** Every store writer uses a [guarded transaction](internal/postgres/driver.go).
   It takes that same lock, then checks the owner, epoch, schema version and
   expiry in a fresh read-committed snapshot and again before commit. This
   includes implicit writes, prepared statements and `RETURNING` rows.
   Promotion skips a held lock. Dedicated readers use read-only transactions.
   A process-local key resolves to one term, never to its successor or to a
   database URL. Even failed release retires every handle for the term.
3. **Recover.** Restore reservations and check the execution profile before
   exposing `/leaderz`. The local admission and WebSocket gates expire three
   seconds after the start of the last successful acquisition or renewal.
   They can close early; only the database can grant write authority. On
   handoff, withdraw the route and fence the writer before stopping workers,
   so a former leader cannot cancel remote work that can still be adopted.

The [PostgreSQL journal](internal/history/postgres.go) keeps original event
and checkpoint bytes. It shares sequence checks, replay, group commits and
domain types with SQLite. The stores implement dialect-specific queries and
triggers; the driver handles parameter binding. A transactionally updated
revision replaces SQLite's connection-local change detector. No pipeline
VM, handler or object transfer holds the leadership lock while doing work.

Election assumes one authoritative PostgreSQL primary. Surviving a database
failover without losing acknowledged commits requires synchronous replication
and exclusion of the old primary. Two independently writable copies cannot
fence each other.

### Live administration

The [administrative SDK](internal/orchestration/admin.ts) has its own entry
point and [local evaluator](internal/orchestration/admin.go). The CLI bundles
static relative imports and evaluates the module in a restricted VM without
workflow or host hooks. Only normalized data crosses the management API.
Workflow publication cannot apply it. Database connectivity, TLS, identity
bootstrap, secrets, worker capabilities and hard execution ceilings remain
deployment inputs.

The dashboard, CLI and declarative client share the [planner](internal/admin/plan.go)
and [coordinator commit path](cmd/nebula/management.go). A plan binds the
normalized edits and reviewable changes to a persisted installation ID and
revision. Apply verifies the plan against current resources, including access
grants, and checks pool membership and active catalog references again before
commit. Resources have stable keys. Adoption is explicit; omission retains
the previous resource. Archival closes new admission but preserves a queue
for earlier submissions. Pauses and maintenance holds have separate lifetimes.

The lock order is coordinator admission, access policy fence, ledger writer.
The version check, state and ownership update, grant changes, audit records
and change history commit together on SQLite or the fenced PostgreSQL writer.
Readers use immutable snapshots. On election or restart load those snapshots
before restoring holds and recovering runs; deployment defaults seed the
first installation only. A scheduler update modifies queue objects in place,
preserving ready heaps, virtual service, permits and leases. It makes no
storage calls. Recorded scheduling changes feed the same driver used by
historical simulation. Retention takes a policy snapshot per cleanup pass.

[Registration](cmd/nebula/agent_registry.go) exchanges an invitation bound to
one worker ID and pool for a worker-generated credential. Consuming the token,
checking capacity and recording the identity are one transaction. Only
credential digests are stored on the coordinator. Connection setup verifies
the current registration under the hub lock. Moves and revocations require
an idle, drained or offline generation; disabling closes placement but allows
already authorized results to return. Retired IDs cannot fall back to shared
credentials. Project pool restrictions narrow existing execution permissions,
which are checked again at the durable authorization boundary.

### Admission and fairness

The coordinator saves a submitted module graph, input and grant profile before
replying. Admission bounds active VMs including group waiters. The
[launch resolver](internal/catalog/configuration.go) supplies both previews
and admissions. The inbox transaction records effective limits, sources,
identity and policy versions without copying inputs into the inspector.
Wake and recovery reuse recorded launch values. The root SDK hook resolves
input-dependent groups before the first command. Child scheduling defaults
come from the verified module's declaration table, without adding fields to
the replay-pinned command or changing the executable bundle.
Compilation can run in parallel. Group admission follows submission order so
a slower earlier bundle cannot supersede a newer run.
A new priority changes selection without changing the definition digest.
Run group policies govern active runs. Pauses, drains and operator priority
changes survive restart. The submission stays available across waits so a
crash immediately after a firing can still recover. The execution fingerprint
and wake profile distinguish standalone, shared and remote-only process
execution. A manual resume cannot bypass coordinator admission.

On [restart](cmd/nebula/restart_test.go), read the accepted IDs and journal
tails, excluding sleepers. Inspect interrupted histories one at a time and
restore outstanding remote permits before starting any VM. If the backlog
exceeds `maxRuns`, admit permit owners first, preserving order within each
class. Only these owners may temporarily exceed a reduced `maxRuns`: otherwise
every slot could wait for a permit held by a run that cannot enter. Load each
remaining pinned program only as a slot opens.
The remaining queue holds IDs and event kinds; the journal owns the payloads.

On [shutdown](cmd/nebula/shutdown_test.go), close admission and readiness
before canceling the coordinator context. Allow in-flight turns to suspend
or finish, including committing outcomes and replying to attached clients.
After grace expires, a shutdown cause distinguishes a safe, queued stop
from an operator cancellation. When draining returns attempt results, the
engine still records the terminal event, including any uncertainty.
WebSocket handlers join the coordinator's workers before the ledger closes.

Each ready **physical attempt** is a scheduling unit. Joins, pipeline frames,
sleeps and retry delays consume no worker capacity. A session batches ready
requests and uses one buffered notification for grants. The policy runs
synchronously on admission, release and operator or fleet changes, without
network or database calls. Consecutive requests with identical constraints
carry a skip count. Counts by permit let the selector skip an entire run
when all its requests are blocked on saturated groups, even if interleaved.
The per-run worker cap, queue active-run cap, named permits and agent capacity
are checked before the reservation is visible. No permit is held while waiting
for other resources. A queue counts a run while it has active reservations.

[Selection](internal/scheduler/select.go) compares priority class first
(critical, ordinary, idle), then weighted virtual service between queues.
An assignment charges its dominant fraction of metered agent resources in
core equivalents, divided by queue weight. This approximates fairness by
requested capacity per start, not historical wall-clock usage. Within a queue,
ordinary priority rises one level every 30 seconds up to high. Least-recently
served run and submission order break ties. Backfill can skip a large request;
after eight other starts or 30 seconds, a feasible non-idle request can collect
capacity on one agent. Impossible requests never reserve a machine. The
[policy tests](internal/scheduler/policy_test.go) inject virtual time into the
production selector. `go test ./internal/scheduler -bench Fanout -benchmem`
measures wide batches with no permit, one permit and four interleaved permits.

[Placement](internal/scheduler/placement.go) filters handler, pool, OS, arch,
labels, workspace ownership, drain state and resources. A matching preferred
CPU allocation and recently verified artifact locality break placement ties.
Locality hints are bounded and advisory; input verification remains mandatory.
A workspace retains its registration generation and disk high-water mark
until cleanup. Other resources return on each completion. Reusing an agent
name never transfers ownership of a directory.

The [coordinator](cmd/nebula/execution_access.go) intersects the execution
account's `use` grants with project and pipeline boundaries. Each scoped
run receives exact agent IDs and assigned pools, including configured
offline workers. A nil scope is unrestricted; an empty scope denies all.
The embedded `local` registration follows the same checks. Named credentials
establish machine identity; shared enrollment cannot satisfy a restricted
run. `manage` permits drain and resume without implying `use`. Queue weights,
labels and workspace affinity never expand permissions.

The [scheduler](internal/scheduler/scope.go) checks scope in memory during
admission, placement, backfill, preemption and stale-offer handling. Policy
edits refresh live scopes. A forbidden pool or revoked workspace pin fails
with `agent_access`; eligible offline workers can still reconnect. A root
run group may supersede another pipeline's runs only with operator authority
over that pipeline.

### Authorization and recovery

1. Commit `ready` with inputs identified by digest. A [lease](internal/scheduler/session.go)
   holds capacity. An offer is revocable. The agent validates the assignment
   and accepts it without running a handler. The VM owner keeps processing
   other grants, results and deadlines during network round trips.
2. Recheck the original actor, execution account, revision and chosen agent
   under a policy read fence. Hold it through the `authorized` commit, which
   checks cancellation and the journal sequence atomically. Only then can a
   local worker execute. Revocation stops new authorizations, including on
   retry, recovery repeats and wake-up. It does not erase existing outcomes.
   Remote execution also persists an opaque token bound to the run, invocation,
   attempt, agent and connection generation **before** sending `start`.
3. Remote agents verify inputs, run the handler, publish outputs, and atomically
   spool the outcome locally. The coordinator verifies artifacts, journals
   the result and checkpoint, then acknowledges the token. This ordering lets
   a lost acknowledgment be sent again without another side effect.
4. A disconnect stops new admission. Heartbeats renew ownership. A reconnect
   within the lease reconciles known tokens and resends unacknowledged
   completions. After coordinator restart, [recovery](internal/cluster/recovery.go)
   restores permits for outstanding remote receipts across the inbox before
   admitting new work. It accepts only matching, unexpired receipts.
   Replay never infers success from a timeout. An unresolved authorization
   needs an explicit, unspent repeat policy or recovery stops. This includes
   a crash between authorization and actual start. Lost mutable state cannot
   be reconstructed. A rejected receipt fences that token in the private
   lease ledger; expiry or a generation renewal cannot turn invalid evidence
   into permission to repeat.

The [transport adapter](internal/cluster/protocol.go) uses v5 or v6 JSON on
an authenticated outbound WebSocket, with bounded best-effort logs and a
priority control channel. Heartbeats are sent every five seconds when idle;
the reconnect grace is 30 seconds. An offer contains placement metadata.
Only the accepting connection receives command input with `start`.
[Archive transfers](internal/cluster/archives.go) require agent authentication,
`X-Nebula-Agent` and `X-Nebula-Attempt`. The active assignment permits its
input tree and at most one upload for a declared output. Completion, release,
cancellation or lease expiry stops issuance of new grants. Recovered
receipts grant none.
Receivers verify size and SHA-256 before atomic publication. The coordinator
assigns pools and limits advertised handlers to its grants. Workers and
publishers remain trusted within their execution domain. Neither Sobek nor
a working directory is a sandbox.

#### Remote process handlers

The [registration filter](internal/cluster/extensions.go) intersects
advertised names with coordinator grants. An extension requires v6 and an
exact public descriptor: bundle name, version, process protocol, sorted
handlers and digest. A remote-only coordinator retains descriptors and
rejecting registry entries, and removes these handlers from local capacity.
Only effective names enter scheduling. The offer pins a digest; the agent
checks it before accepting, and input still travels only at authorized
start. A reconnect cannot change the session fingerprint. Live adoption
requires the original run profile, token and a compatible registration.
An explicit invalid-result receipt is acknowledged after commit, so bad
stdout cannot become a lost attempt eligible for recovery.

The fleet record retains incompatible and ungranted installations for
diagnosis. Administrator `GET /api/extensions` joins grants with provider
state. `POST /api/extensions/plan` accepts `handler`, optional `agents`
and `since` (default `24h`). It shares the fleet study budget and 30-second
deadline. The [projection](internal/fleet/extension_impact.go) removes every
handler of the selected bundle from the chosen providers for the window.
It preserves their remaining capacity and replays all captured demand,
including unrelated pipelines competing for the same resources. Usage is
by logical handler name, not a reconstruction of past installed versions.

#### Remote file bindings

[Registration](internal/cluster/bindings.go) intersects v6 worker pins
with exact coordinator grants. A binding capability carries only name,
optional type and digest. A remote-only coordinator discards the loaded
resolvers and advertises no local binding capacity. Agents verify each
offer against their installation and the coordinator's accepted set.
Resuming a live attempt requires confirmation of its original pins.
A completed receipt can still settle the original authorization after
the worker loses capacity. This includes failed publication of a bound
`exec` result, which must not permit a second effect.

Administrator `GET /api/bindings` lists the public catalog and accepting
workers. `POST /api/bindings/plan` takes `name`, optional `agents` and
`since` (default `24h`) under the same fleet study budget and deadline.
The [forecast](internal/fleet/binding_impact.go) removes one logical
capability on the selected workers, preserving the rest. The model
does not infer a provider-wide failure or resolve credentials. A stale
pin cannot contribute matching capacity even in the baseline.

#### Fleet membership and maintenance

The [handshake](internal/cluster/negotiation.go) advertises a build manifest
in the v5 registration envelope. Both ends verify the highest common
protocol. A peer without a manifest can speak only v5. Neither version
changes the authorization, receipt or epoch rules. v6 adds a health
sample to `ready` and heartbeats: state and spool directory write probes,
pending receipt count and client certificate expiry. The probes run
independently of the socket writer. Registration counts receipts during
the replay scan; completion and acknowledgment update the count.

The [hub](internal/cluster/fleet.go) persists effective registrations and
the last twelve connection and health events. It uses a per-agent event
timestamp to prevent a late disconnect write from replacing a newer
registration. Normal heartbeats update memory only. Inventory combines
these records with live scheduler reservations, pending assignments and
recovery tokens. The embedded agent is derived from the coordinator. A
stored record supplies neither live capacity nor authority to resume a
workspace. Restart treats every remote agent as disconnected.

The scheduler has two independent gates. Hard drain blocks every new
placement, including a workspace continuation. Maintenance allows only
operations holding a live pin on the same registration. An expired agent
cannot transfer that pin to a replacement. Admission also checks holds
when sending an offer, since a grant can predate an operator action.
Existing attempts keep their cancellation, completion and recovery paths.
The [hub combines](internal/cluster/fleet_action.go) manual drain,
quarantine, connection health and recovery into the hard gate. It
restores holds before accepting work and registers new capacity closed.
Batch updates publish all effective gates in one scheduling pass.

`maintenance` is a live observation. A disconnect, stale health sample,
active reservation, pin, pending assignment, unresolved recovery or
unverified receipt blocks it. After a completion, the hub waits for a
subsequent spool report. Legacy v5 can confirm transport liveness but
cannot report its spool or prove a build identity.

#### Rolling upgrades and forecasts

The [planner](internal/fleet/plan.go) sorts remote IDs, skips verified
targets and counts those agents toward minimum availability. It compares
wire ranges, storage and history epochs separately. A version string
alone never establishes a new release contract. Installation and binary
provenance belong to the deployment system.

The [rollout](internal/cluster/rollout.go) freezes the selected IDs,
scheduling fingerprints, build manifests, canary, batches and availability
floor. The hub serializes operator writes. It stages the cursor and holds
in one fenced transaction, then checks live preconditions under the peer
lock before committing and publishing the gates. Releasing a verified
batch and holding the next are separate commits. If capacity falls or the
coordinator exits between them, the next batch remains `ready`. Recheck
availability before entering it. A revision identifies one transition;
a retry cannot advance twice. Abort stops progression and preserves holds.

Maintenance plans and optional upgrade forecasts share the live simulation
reader, single-study limit and 30-second budget. They capture at most
100,000 runs and steps from completed projections, which can lag recent
executions. Each pass uses today's accepting fleet and queue configuration.
The [replay](internal/fleet/plan_projection.go) starts empty and removes a
batch for the entire window. It reports stalled pipelines separately from
duration percentiles. More than 256 batches, 250,000 items per pass or
two million overall omit projections with a warning. A forecast never
authorizes a change.

#### Live adoption

The agent persists its highest accepted epoch before becoming ready. It
rejects an older welcome or a control frame from a different epoch. On
disconnect it retains running processes for up to 15 seconds while trying
to reconnect. A same-session reconnect can resume the existing reservation.
After a promotion, the agent presents its running tokens separately from
completed receipts.

The [new leader](internal/cluster/adoption.go) matches a token against both
the interrupted journal authorization and the authenticated agent. An
atomic update checks the run, invocation, physical attempt and unexpired
lease using primary time. It moves only that token to the new generation
and returns the original input digest and upload permission. No second
offer, input delivery or start is sent. A busy peer needs one renewal write
per heartbeat interval, regardless of the number of tasks.

The scheduler keeps the peer drained while adopted commands occupy it.
Their permits survive replay, including while a sibling reconciles.
Unconfirmed cancellation retains a reservation until termination or expiry.
Unadopted commands stop and mutable scopes are discarded. If evidence of
completion is missing or invalid, the original recovery rules apply.

### Resource enforcement and preemption

[Linux process quotas](internal/local/governor_linux.go) use delegated
cgroup v2 controllers. Minima are reserved globally. Locally, an elastic
command may borrow spare CPU up to its preference. Shrinks must succeed before
the next process is created inside its cgroup. Disk and ungoverned executors
use admission accounting. A critical reserve remains available even when
ordinary work is queued.

Ordinary reprioritization never interrupts effects. Explicit restartable
[preemption](internal/scheduler/preemption.go) cancels one physical attempt,
retains capacity until its executor returns and records confirmed termination
as `preempted`. Only then may an immediate retry deadline release a new
attempt. Two preemptions per invocation are tracked separately from the retry
limit and backoff exponent. An ambiguous remote result cannot trigger this
path. Cooperative in-command checkpointing is future work.

### Durable signals (10)

A [signal](README.md#wait-for-an-external-event) is a lazy task addressed by
`(run, name, key)`. A named run may register one wait and accept one message
per address, in either order. The application supplies a synchronous decoder.
The [review example](examples/signals/) treats a human decision as an ordinary
external message. The service that interacts with people owns its permissions,
audit trail and business rules.

1. **Register.** The dispatch transaction records the invocation, name, key
   and absolute deadline. There is no physical attempt, worker reservation or
   agent assignment. The execution owner can still process other completions.
   When all remaining work is waiting, one wake-up row covers the entire run.
2. **Admit.** A local writer, a caller with `signal` or a declared source route
   can deliver to a started run. Message IDs deduplicate per run. A source
   route fixes the project, pipeline and signal; the source decoder supplies
   the run ID, key and payload. The writer verifies run provenance and commits
   the message, source receipt and any ordinary trigger deliveries together.
   Routing is an admission check, unlike a subscription's asynchronous filter.
3. **Wake.** A matching message advances the indexed wake-up. Suspension
   rechecks the inbox so a message arriving just before the `waiting` commit
   cannot be lost. In-process notifications are coalesced hints. Indexed
   discovery covers restarts and other processes. While a run also has
   outstanding physical work, its owner checks for signals at 100 ms
   intervals or earlier deadlines. Suspended runs retain neither a VM
   nor an individual polling loop.
4. **Resolve.** Writer-serialized receipt time, not the next VM start time,
   decides whether a message beat its deadline. A receipt at the deadline
   is late. Early messages become deliverable on registration. Commit the
   outcome under the expected journal version before resuming TypeScript.
   The writer rechecks delivery order under the same lock. If an earlier
   receipt won the lock without changing the journal version, the owner
   selects again without disturbing in-flight attempts. A competing owner
   or cancellation changes the version and stops that claim. The inbox has per-run count and
   byte limits; private recovery data is verified against the journal digest.
   Late retries cannot deliver a second result.
5. **Replay.** Deliver recorded outcomes in journal order, without consuming
   another message or consulting a new clock for old waits. A decoder error
   rejects the task after the delivery commits. A rerun gets a new identity.
   Insights sums wait durations separately from worker time. The coordinator
   counts newly committed registrations, receipts and timeouts with fixed
   metric names, never a label per key, signal or run.

## Workload and resilience simulation (24–25)

The [simulator](internal/simulation) owns a private scheduler, a virtual
clock and an event heap. No coordinator, execution registry, process
runner or artifact store is attached. Three inputs are independent:

- A [workload](internal/simulation/model.go) supplies relative arrivals,
  dependency graphs, timings, policies and complete fleet snapshots.
  Workloads can be synthetic. [Capture](internal/simulation/capture.go)
  scans the terminal-run index, closes that cursor and inspects public
  journals one at a time. It keeps only scheduling metadata. An ephemeral
  join on run ID adds optional admission samples. Group numbers preserve
  equality across runs without publishing argument-derived keys.
- A [scenario](sdk/simulation.ts) changes the workload. Preparation
  preserves ordering, gaps and coincident arrivals. Fractional demand
  carries across arrivals per pipeline. A longer horizon repeats the
  original window, restoring its opening topology on each boundary.
  Fleet and step overrides apply to every occurrence. Unmodified
  graphs are shared; a scenario cannot mutate a later baseline.
- An optional [local flow](internal/orchestration/simulation_flow.go)
  replaces the candidate's graphs. Every arrival uses a new Sobek VM
  and the same promise pump as production. The simulator returns mock
  deliveries on completion, so a `catch` can issue different work.
  Baseline and calibration still replay the original graphs. The
  dashboard accepts scenario data only.

### Sampling and reconstructing work

`--record-simulation` enables a [bounded recorder](cmd/nebula/simulation_record.go).
Admissions enter a 1,024-item channel without blocking. The analytics
worker flushes up to 128 rows per statement and checks for fleet changes
every 250 ms. The scheduler timestamps the latest change, returning no
copy if the worker has already seen it. A fast connect/disconnect or
drain/undrain can disappear between reads. Drops increment telemetry.
The [SQLite and PostgreSQL tables](internal/history/simulation.go) are
disposable, with bounded pruning and a 30-day history plus the preceding
fleet snapshot. Disabled recording creates no simulation tables.

[Graph reconstruction](internal/simulation/capture_graph.go) uses data
and control edges and nested entry/exit joins. Settlement order keeps late
race losers off the path to the winning result. A ready delay subtracts
observed predecessor completion from observed readiness; it never adds the
old queue time to the new queue. Attempt samples retain correlated service,
transfer and backoff times. Timers, external waits and orchestration gaps
hold no leases. Without samples, overlapping observed work gives a lower
bound on relevant fleet capacity. Filtering out competitors can make
that estimate optimistic for the selected pipeline.

### Deterministic scheduling and fault boundaries

The [event loop](internal/simulation/clock.go) merges a sorted arrival
cursor with pending events ordered by microsecond, kind and insertion
sequence. At a boundary, finishing commands deliver before control
changes. Simultaneous controls take effect together. After arrivals and
zero-time joins, the [scheduler driver](internal/scheduler/driver.go)
dispatches ready work in reservation order. It runs the production
placement, priority, queue, fairness, concurrency and reclaim decisions.
The simulator releases reservations on acknowledgment; losing contact
does not immediately free a running command's permit.

Fault masks layer over the latest snapshot. Disconnects model the
15-second detached execution grace and 30-second receipt deadline.
Crashes interrupt active work. A lost outcome stops the run or consumes
its one allowed recovery repeat; loss of a mutable scope stops the run.
Ordinary failure backoff uses the [engine's retry policy](internal/engine/timer.go).
Coordinator and database outages hold grants and commits. Service
recovery spans first onset to final restoration. Workload recovery adds
the time until pending receipts clear and the ready queue returns to its
pre-fault size. Unrecovered intervals are censored at the horizon.

[Analysis](internal/simulation/analysis.go) compares equal-duration
baseline and candidate windows. Calibration always compares the original
window. Queue attribution integrates scheduler blocking counts between
events. Critical paths maximize execution time, excluding queue and waits.
A rising minimum among samples in each successive quarter flags growth
over that window. Sensitivity and N−1 replay independent changes against
the candidate. Iterations resample whole historical runs by pipeline;
traffic bursts use a separate random stream from attempt failures.
Trial seeds and report order are independent of worker assignment.

The model does not extrapolate new branches from a recording, replace
recorded child waits with simulated child completions, predict future
cache hits or infer hardware speed from CPU capacity. It excludes
in-progress demand and does not recreate run-level group admission,
coordinator startup or broker behavior. Missing measurements, inferred
capacity and unfinished work belong alongside the projection. A close
calibration alone is not evidence that a different fleet will behave
as predicted.

## Data, workspaces and caching

| Data | Representation | Ownership |
| --- | --- | --- |
| Small value | Versioned, serializable payload | Stored in a recovery checkpoint referenced by history |
| File, directory or blob | Immutable reference with kind, digest and size | Artifact store; executors verify contents |
| Workspace | Scoped, mutable directory on a worker | Executor; snapshot selected outputs before cleanup |

### Local process steps

The [build pipeline](examples/build.ts) runs two configurations of a small C
project from a shared source snapshot:

```ts
import { exec, snapshot } from "@nebula/sdk/build"

const tree = snapshot()
const compile = (mode: string) => exec(`build-${mode}`, {
  input: tree,
  argv: ["make", `MODE=${mode}`],
  outputs: ["bin/hello"],
  cache: { tools: ["cc"] },
})
await all([compile("debug"), compile("release")])
```

The [build helpers](internal/orchestration/build.ts) share the core task
resolver. `snapshot()` captures only the directory granted by `--source`.
Registries and mocks identify this step as `snapshot`.
Both named invocations target the same `exec` handler. These commands have
no environment and require the host grant `--allow-exec`.
Invocation names and handler identities are both checked during replay.

1. The [artifact store](internal/artifact/store.go) streams a sorted tree into
   an uncompressed tar archive while hashing it. Normalized headers preserve
   names, regular file contents, executable bits and directories. Symlinks and
   special files are unsupported. The store reuses a verified existing object
   or syncs and atomically renames the new archive under its SHA-256 digest.
   Concurrent identical snapshots share one object. The reference contains
   `kind`, `digest` and archive `size`.
2. For standalone `exec`, the [local runner](internal/local/runner.go) creates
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

### Portable execution environments (12)

The [SDK](internal/orchestration/environment.ts) creates immutable plain-data
requests with a name, image and network mode. A pipeline can import or
construct these values without a registry or project file. The
[discovery VM](internal/orchestration/environment_list.go) collects
module-level declarations through a temporary hook. It has no execution
handlers. The [simulator](sdk/testing.ts) applies replacements in a single
run, exposing requested and effective values to mocks. Both adapters keep
the request alongside scheduling metadata, outside the handler's JSON input.

1. **Resolve.** Only `exec` and the two workspace operations accept a
   request. Orchestration cannot supply a pin. Before admitting the first
   turn that needs a name, the owner checks the run's grants and resolves
   one [execution contract](internal/environment/spec.go): version, executor,
   OS, architecture, and, for containers, repository digest and network.
   The platform defaults to Linux and the owner's architecture for containers.
   An explicit `NAME=host` override instead pins a host platform and requires
   host execution permission. Missing or incompatible grants fail the turn.
2. **Pin.** The [OCI resolver](internal/oci/resolve.go) normalizes short
   names to Docker Hub repositories. An explicit SHA-256 reference needs
   no lookup. For tags the configured CLI inspects local metadata first.
   A matching installed image needs one unambiguous digest for that
   repository. Otherwise, on a miss or platform mismatch, the resolver reads
   registry manifest metadata for the target. An installed index digest and
   a platform-specific manifest digest are both valid pins. The runtime
   receives the exact digest and platform, never the mutable tag. Credential
   lookup and layer transfer stay with the runtime.
3. **Record and replay.** The [engine](internal/engine/environment.go)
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
5. **Execute.** The [container backend](internal/local/container.go) uses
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

The [workspace helper](internal/orchestration/workspace.ts) implements
`workspace(tree, body)` as a lazy pipeline. Its data dependency is the input
tree. Each `ws.exec` or `ws.snapshot` is an individual step; the parent
invocation identifies the scope. Only the input reference and arguments
cross the host boundary. The working directory stays local to the executor.

The [workspace executor](internal/local/workspace.go) materializes the tree
on the first operation. Container commands each start fresh against the same
writable directory. The [scheduler](internal/engine/scopes.go)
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
normally. `snapshot()` still reads the checkout on each new run; changes
invalidate consumers at **whole input tree** granularity.

The [local cache](internal/local/cache.go) belongs to the executor. The engine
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

### Shared immutable archives (19)

With [S3](internal/artifact/s3.go), the local artifact directory is a
disposable cache. The PostgreSQL journal binds to a credential-free hash of
the endpoint, region, bucket and prefix. The prefix also carries the journal's
storage identity. Without S3, shared filesystem deployments check a random
volume marker: identical paths on different hosts need not share bytes.

Agents get signed, one-minute GETs for the assigned input or 15-minute
part PUTs for one staging upload. These bearer grants remain usable until
expiry or the end of the multipart upload. Agents never receive the storage
secret, and requests to object storage use a separate HTTP client. The
[coordinator](internal/artifact/s3_objects.go) completes staging, streams
the bytes through SHA-256 and checks length before copying that version
into the final digest key with conditional completion. A competing writer
must have published the same verified bytes. Transfer retries can request
fresh staging grants without repeating the command. A cache validator
avoids downloading unchanged objects; verification hashes authoritative
bytes even if a cached copy exists.

[Offline collection](internal/maintenance/remote.go) inventories canonical
objects and marks journal roots in temporary tables before deleting anything.
It refuses unreconciled submissions and checks the ETag on each delete.
An ETag can recur when identical content is published again. To prevent a
late delete from removing newly referenced bytes, the collector commits a
promotion interlock before issuing deletes and releases it only after all
have succeeded. An ambiguous outcome requires [operator recovery](deploy/README.md#offline-verification-and-cleanup).

## Storage lifecycle (14)

[Local maintenance](internal/maintenance) uses the instance's existing SQLite file
and artifact directory. A pass has its own single-connection SQLite handle
with file-backed temporary tables. It needs no scheduler slot or VM.
`serve` starts a cancellable loop only when a duration is configured. The
dashboard requests a report explicitly; one scan at a time per server keeps
these reads out of the live feed. Category totals measure payload bytes in a
read snapshot. File sizes and eligibility are estimates taken during the scan.

### Retire whole runs

Reports, previews and deletion use the same [history plan](internal/maintenance/history.go).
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

## Delivery and verification

**Working now:** the Go integration tests exercise the shared-build CI scenario
with injected handlers and SQLite history. One build feeds concurrent checks,
both failures are observable and publication requires both checks to pass.
The [recovery test](internal/orchestration/recovery_test.go) exits a process
after the build commit but before the SDK receives it. A fresh process resumes
both checks without dispatching a second build.

The [local build test](cmd/nebula/local_test.go) compiles and executes debug
and release binaries, exports the published trees and resumes without a live
checkout. It also checks that a missing artifact stops replay. The
[workspace tests](cmd/nebula/workspace_test.go) exercise the same project in
separate configure, compile, link and check steps, including cancellation,
cleanup and interrupted histories.

The [dashboard integration test](internal/dashboard/server_test.go) uses
separate writer and reader connections to observe logs before completion and
cancel a live run with queued work.

The [catalog integration tests](cmd/nebula/catalog_test.go) publish and launch
over HTTP, check runner permissions, race a launch plan against revocation,
exercise reruns after source removal and distinguish recoverable prefixes
from authorized effects. Embedding remains optional: an SDK may eventually
manage the local process without a second implementation of orchestration.

The [access integration tests](cmd/nebula/access_integration_test.go) cover
delegated runs on a named worker, scoped publication, trigger execution,
group supersession and revocation across a restored signal wait.
[Dashboard tests](internal/dashboard/access_test.go) exercise filtered
pagination, live stream expiry and independent run-data permissions.
[Account tests](internal/access/accounts_test.go) exercise competing
setup requests, rollback, last-administrator protection on SQLite and
PostgreSQL, and concurrent password changes. [HTTP tests](cmd/nebula/account_setup_test.go)
cover the bootstrap token, local opt-in, restart and session revocation.
[Protocol tests](internal/cluster/protocol_test.go) check that input stays
on the coordinator until durable authorization.

The [durability tests](internal/orchestration/durable_test.go) advance a
virtual clock across restarts, exercise parallel timers and reject retries
with missing outcomes. The [service tests](cmd/nebula/serve_test.go) race
two owners against one wake-up and verify cancellation and grant matching.

The [coordinator integration test](cmd/nebula/coordinator_test.go) runs a
remote workspace through the actual API and agent, verifies streamed logs
and exports the uploaded tree. [Admission tests](internal/engine/admission_test.go)
exercise interrupted authorizations, concurrent writers and recovery alongside
queued siblings. [Receipt tests](internal/cluster/recovery_test.go) cover
expiration, duplicates and incorrect agent identity.

[Delivery tests](internal/trigger/delivery_test.go) cover bounded catch-up,
revision pinning, transactional admission, downstream completion and retention.
[Hook tests](cmd/nebula/triggers_test.go) exercise authentication, provider
filtering and concurrent retries.

[Observation tests](cmd/nebula/telemetry_test.go) cover commit conflicts,
replay, administrator access and CLI parity. The
[projection tests](internal/history/statistics_test.go) exercise restart,
concurrent rebuilds and late completions. [Agent tests](internal/cluster/usage_linux_test.go)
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

The [signal integration tests](cmd/nebula/signal_test.go) cover early
delivery, pinned wakes, competing owners, cancellation, private payloads,
source and runner boundaries, and replay across independent CLI calls.
The [engine tests](internal/engine/signal_test.go) also simulate a receipt
winning the write lock after a timeout or timer has been selected.

For the milestone 10 scale check, we copied the SQLite rows of one suspended
run to seed 1,000 and 100,000 waits on Linux tmpfs. Startup through the first
telemetry request took 13 ms and 186 ms respectively, with 22 and 23
goroutines and zero active attempts. Eight clients signaled 500 randomly
selected runs; all 500 finished in 1.35 s and 1.24 s respectively.
This measures indexed waking and recovery, not launch throughput or
physical disk latency.

The [host crash test](cmd/nebula/recovery_test.go) kills standalone and
coordinator processes between an effect and its result. It checks live-owner
exclusion, a second interruption, pending cancellation, recovery without a
checkout, and separate retry and recovery counts.

The [placement](internal/scheduler/environment_test.go),
[replay](internal/engine/environment_test.go) and
[transport](internal/cluster/environment_test.go) tests exercise pins, grants
and workspace identity. [Runtime tests](internal/local/container_test.go)
exercise CLI argument boundaries, cache isolation, cancellation and cleanup
with test doubles. On a Linux worker, run the real [isolated build](examples/isolated.ts)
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

**Milestone 13A** establishes a [reproducible benchmark suite](benchmarks/README.md),
including a [kernel-style build](benchmarks/testdata/kernel/build.ts) with a
native Make control. Large cases are opt-in. The [measured baseline](benchmarks/baseline.md)
prioritizes improvements that preserve authorization, result commits and
replay order.

**Milestone 13B** [compares those optimizations](benchmarks/optimizations.md).
The SQLite journal and remote lease ledger independently group waiting writes.
Each writer takes ready requests only; a group has one durable commit and no
timer. A claimed caller waits for the outcome before authorizing effects or
delivering results. Journal savepoints isolate individual conflicts. The
dashboard uses indexed history windows and separate read connections; its
live feed starts with a fresh snapshot on every reconnect. The scheduler
indexes equivalent waiting heads and falls back to checking candidates
individually when their eligibility or aged priority can differ.

**Milestone 14** adds [maintenance tests](internal/maintenance) and a
[CLI round trip](cmd/nebula/maintenance_test.go) that backs up a suspended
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

**Milestone 15** adds [scoped placement](internal/scheduler/benchmark_test.go)
and [scoped history](internal/history/sqlite_benchmark_test.go) benchmarks.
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

**Milestone 16** adds generated starters, a [packaged SDK](scripts/build-sdk.mjs),
[`nebula check`](cmd/nebula/check.go), source diagnostics, shared simulation
fixtures and opt-in npm imports. `npm run test:pack` installs a tarball in a
clean consumer and checks declaration emission under NodeNext and Bundler.
The [standalone replay test](cmd/nebula/packages_test.go) upgrades and removes
the package, replays without repeating effects, then verifies rejection of
changed local code and corrupted checkpoints.
The [conformance suite](internal/orchestration/conformance_test.go) runs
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

**Milestone 17** adds [structured child runs](cmd/nebula/children_test.go)
and [child simulation](sdk/testing-children.test.ts). Recovery tests reopen
SQLite between dispatch, suspension, admission, child start, child finish
and parent delivery. A canceled reservation cannot start after recovery.
The [matrix example](examples/matrix.ts) built x86-64 and AArch64 objects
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

### Milestone 18: Reliability and release checks

The [reference workflows](examples/workflows/README.md) run unchanged on a
standalone CLI and coordinator. In a separate-agent trial, four CI children
checked one shared input tree. The release and incident workflows suspended,
both peers restarted, and an external signal and routed event resumed the
original runs. Repeated producer input returned the same receipt and one
launch; changed content with the same ID returned 409. The
[self-build](RELEASE.md) produced byte-identical CLI and SDK artifacts to a
direct build and installed them into a fresh starter.

The SDK review found that simulation could reject a slow child or return
success after cancellation during a retry even though the engine still had
outstanding work. Twelve Node/Sobek scenarios now include race winners with
timers, children and retry backoff. Both sides preserve the winning value
while draining previously dispatched work. Simulator permits are shared
across children; consumed callbacks are discarded in batches. The trace
and typed call history still scale with the number of invocations and
attempts. `map` limits concurrent demand, not the size of a returned array.

#### Fault and resource checks

- [Seeded recovery](internal/orchestration/seeded_recovery_test.go) compares
  parallel DAG results with an independent evaluation. Losing a write or its
  acknowledgement must preserve recorded checkpoints and either produce the
  original result or consistently refuse an unknown effect. Seeds 1–60
  passed under the race detector. To reproduce a single case:
  `NEBULA_TEST_RECOVERY_SEEDS=42 go test -count=1 -run '^TestSeededRecovery$' -v ./internal/orchestration`.
- [Process drills](cmd/nebula/fleet_failure_test.go) kill real loopback peers
  after artifact publication, drop an acknowledgement, corrupt a receipt
  and lose cancellation during disconnect. The tests check an external
  effect marker, original result, permit release and worker cleanup.
- [Page limits](internal/history/storage_fault_test.go), a
  [commit failure](internal/maintenance/retention_fault_test.go) and
  [backup stream faults](internal/maintenance/backup_fault_test.go) exercise
  rollback, cleanup and retry without filling a filesystem.
- A 35-second [mixed workload](benchmarks/stability.md) under `-race` on
  tmpfs completed 50 cycles, 100 resumes and 550 grants. Two goroutines
  and six descriptors remained at each sample. Retained heap increased
  about 38 KiB; the largest database and WAL samples were 168 and 644 KiB.
  An idle coordinator with metrics enabled used 0.03 CPU seconds over the
  last 25 seconds of a 30-second sample, with 16 open descriptors and RSS
  near 28 MiB. These short checks do not establish long-term stability,
  power-loss durability or performance on a growing database.

#### Builds and timing

The [Linux 6.18 recipe](examples/linux/README.md) used GCC 16.2.1, GNU Make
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

### Milestone 19: Shared infrastructure

The [fleet test](cmd/nebula/ha_fleet_test.go) uses two coordinator processes,
an agent with one slot and PostgreSQL. It cuts the leader after the first
command writes a marker and two queued IDs are acknowledged. The standby
must promote within ten seconds, adopt the same authorization and finish
all three commands with one start and one finish each. The paused variant
resumes the old process and requires it to reject a submission. Separate
[driver tests](internal/postgres/postgres_test.go) hold open a transaction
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

The [S3 integration test](internal/artifact/s3_endpoint_test.go) checked
multipart uploads, conditional publication, cold and warm reads and stale
delete rejection. An offline collection removed a 12-byte orphan and
verified all retained objects. [Fault tests](internal/maintenance/remote_test.go)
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

### Milestone 20: Fleet operations

The [restart test](cmd/nebula/fleet_http_test.go) checks the canary hold
through coordinator replacement, reconnect, scoped access, ordinary
undrain, premature advance and abort. The [ledger tests](internal/cluster/rollout_test.go)
exercise SQLite and PostgreSQL: lose availability during a transaction,
change a manifest before release, withhold an acknowledgment, retry a
stale revision, recover from an inter-batch pause and start a new rollout.
The [lifecycle tests](internal/cluster/fleet_test.go) also cover adoption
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

The [native benchmarks](benchmarks/README.md) measured 0.63 ms for the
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
The [offline self-build](RELEASE.md) reproduced the 31,498,400-byte
static Linux amd64 executable and 46,907-byte SDK tarball byte for byte.
The starter ran with only the new binary on `PATH`.

### Milestone 21: Process extensions

The [integration tests](cmd/nebula/extension_integration_test.go) reject
same-version code substitution, replay from a relocated copy without a
second effect, and edit the installed source after registration. The
[protocol tests](internal/cluster/extensions_test.go) cover v5 exclusion,
wrong pins and handler lists, reconnects, live adoption, inventory restore
and acknowledgments for invalid results. The [SDK tests](sdk/extension.test.ts)
and [VM tests](internal/orchestration/extension_test.go) exercise lazy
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
`exec` in the [HA fleet test](cmd/nebula/ha_fleet_test.go). After a leader
crash and, separately, a pause and resumption of the stale leader, the
successor adopted the live attempt before the gate opened. Its original
authorization timestamp was unchanged. The active job and two queued jobs
each wrote one start and one finish marker with no recovery repeat.

On Linux amd64, Go 1.27.4 and tmpfs, three 320 ms samples at `GOMAXPROCS=2`
gave these [native benchmark](benchmarks/README.md) medians:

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
The [offline self-build](RELEASE.md) reproduced the 31,727,776-byte static
Linux amd64 CLI and 48,571-byte SDK tarball byte for byte. Both example
pipelines and all four handler fixtures passed with the exported CLI.

### Milestone 22: Secrets and resources

The [integration tests](cmd/nebula/binding_integration_test.go) cover
static checks without credential lookup, rotation, effect-free replay,
selector substitution and remote denial before resolution. [Worker tests](internal/local/bindings_test.go)
exercise private files, cache bypass, output screening, expiry and
revocation. [Protocol tests](internal/cluster/bindings_test.go) cover
incompatible offers, adoption and definitive post-success failures
across reconnect. [Virtual time](internal/secrets/lease_test.go) covers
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
- A temporary variant of the [PostgreSQL HA drill](cmd/nebula/ha_fleet_test.go)
  bound an acquired key to the gated command. The worker alone had the
  bootstrap credential. After a leader crash and separately after a pause and
  return of a stale leader, the successor adopted the active attempt.
  Each active and queued job produced one pair of effect markers.

Five 400 ms samples on Linux amd64, Go 1.27.4 and tmpfs with
`GOMAXPROCS=2` gave these [benchmark](benchmarks/README.md) medians:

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
The [offline self-build](RELEASE.md) reproduced the 31,969,440-byte
static Linux amd64 CLI and 51,050-byte SDK tarball byte for byte. All
nine provider cases, the live resource check and signing example passed
with the exported CLI.

### Milestone 23: Developer feedback

The [CLI tests](cmd/nebula/dev_test.go) replay a run after removing its
input file, compare changed return values, change step arguments and
invalidate a pending sibling. An injected signal leaves the original
suspension intact. Durable resume still rejects the edited program.
[Recording tests](internal/dev/recording/tape_test.go) cover retries, joined
completions, child results, corrupt checkpoints and a live WAL. The
[explanation tests](cmd/nebula/explain_test.go) exercise administrator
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

Five alternating pairs of [orchestration benchmarks](internal/orchestration/benchmark_test.go)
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

### Milestones 24–25: Forecast and failure checks

The [capture round trip](internal/simulation/capture_history_test.go)
executes a run, strips private data and replays its graph. The
[CLI integration test](cmd/nebula/simulate_test.go) removes the original
database and source before running the saved workload. Other tests cover
SQLite and fenced PostgreSQL recording, administrator access, correlated
retries, counterfactual isolation, seeded iteration order, lost workspaces,
overlapping outages, late receipts and [dynamic fallback](examples/simulation).
The [capacity example](examples/capacity) produces byte-identical JSON
including a capped trace on two successive runs. Removing the sole
compiler blocks all 180 candidate builds.

#### Controlled prediction check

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

#### Performance and integration

On Linux amd64, i7-1165G7, Go 1.27.4 and `GOMAXPROCS=2`, three timed
iterations per [runner benchmark](internal/simulation/runner_benchmark_test.go)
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

### Milestone 26: Scale, performance and efficiency

The [comparison runner](benchmarks/cmd/bench) builds the working tree and
an optional trusted Git revision in separate test binaries. The local
profile runs 14 suites. The large profile is opt-in. See the [measurements
and limits](benchmarks/scale.md) for before/after results, resource costs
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

### Milestone 27: Dashboard checks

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

### Milestone 27.1: Account and administration checks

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

### Milestone 27.2: Distributed playground

The [playground](examples/playground/README.md) runs the ordinary binary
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

### Milestone 28: Production qualification

The [qualification runner](benchmarks/cmd/qualify) owns the build, temporary
directory, deadlines and disposable Docker resources. It supplies explicit
test credentials and a candidate executable to [release drills](benchmarks/qualification).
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
[profile coverage and limits](benchmarks/qualification/README.md) before
using a result for a deployment decision.

### Acceptance scenarios

Use these five scenarios as acceptance criteria:

| Scenario | Observable behavior |
| --- | --- |
| Hello world | Constructing a notification sends nothing; awaiting the same handle twice sends once in a failure-free run. |
| Linux kernel | Two builds share one checkout but use independent configurations and produce distinct boot images. |
| CI/CD | Both failed checks are visible in collect mode; neither failure permits publication. |
| External review | Early messages survive restart; advancing virtual time by 48 hours expires an unanswered request without deployment. |
| Large dataset | A bounded map pulls partitions as capacity frees up; restart from a recorded manifest and checkpoint counts each partition once in the aggregate. |

### Open design questions

- Can lint follow library wrappers without warning on intentionally
  undemanded branches?
- Which orchestration restrictions can tooling enforce, and which require an
  isolated runtime for deterministic replay?
- At what point should checkpointing replace replaying a large partition history?
