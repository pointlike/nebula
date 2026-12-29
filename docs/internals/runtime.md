# Runtime and SDK

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Pipelines and tasks](../concepts/pipelines-and-tasks.md)

How the embedded VM turns pipeline code into step requests, and how the Node.js test adapter runs the same code.

## The execution boundary

### JavaScript orchestrates; registered steps do I/O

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
available. For example, `--allow-read` and `--artifacts` enable `snapshot(path)`.
The operator grants a root. The pipeline selects a directory within it and
receives a tree reference. Separate registries let tests substitute fixtures.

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
to Node package resolution. Neither module loading nor an `--allow-read` grant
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

### Process handlers

The [process contract](../../examples/extensions/README.md) separates three
decisions: the author names a step, the operator grants a bundle, and the
scheduler chooses a matching executor. A package can publish a typed
reference through its `nebula` export without granting access to a worker.
The [SDK](../../internal/orchestration/durable.ts) resolves one lazy argument and
runs the input decoder before deriving scheduling metadata. The output
decoder runs after the successful effect is committed. A rejected response
fails the consuming task without retrying the effect. Both decoders run
in the VM on replay and in Node simulation.

The [loader](../../internal/extension) snapshots a bounded directory at startup.
The SHA-256 pin length-frames sorted relative paths and file content,
including entry types and file execute bits. The [grants](../../cmd/nebula/extension_grants.go)
append pins in bundle-name order to the execution definition before
deriving the resume key. This covers the entire operator profile, separate
from the application source digest. A changed implementation under the
same version cannot silently take over waiting work. The snapshot lives
in memory; recovery requires the operator to retain the bundle and its
host dependencies.

The [runner](../../internal/local/extension.go) starts a process per attempt.
It restores a private working copy and reuses host process cancellation,
resource controls, trace propagation and measurements. Literal argv comes
from the manifest, while stdin carries protocol 1, the logical handler,
JSON input and the invocation's idempotency key. Stderr is bounded logging.
Only one bounded UTF-8 JSON result is valid on stdout. Bad stdout and
cleanup failures after success become `invalid-result`, not ordinary exit
failures. The [conformance command](../../cmd/nebula/extension_check.go) validates
all cases before using the same runner. The protocol needs no persistent
process, language runtime inside the binary or executable transfer.

### Secrets and resources

The [SDK](../../internal/orchestration/bindings.ts) keeps declarations in a
private weak map. A reference cannot be serialized as ordinary step data.
`secretFiles` and `resourceFiles` produce [logical requests](../../internal/binding/model.go)
sorted by environment name. Each request records that name, the binding
name and, for resources, its versioned type. The same metadata drives
placement, replay and mock assertions. Capacity reservations are separate.

The [operator configuration](../../internal/secrets/config.go) is read once per
host. SHA-256 pins cover logical names and source identity, including
provider aliases, bundle digests, selectors, configuration, bootstrap
variable names and timeouts. Resource pins incorporate the nested secret
pins. The execution profile includes the full sorted set of binding pins.
It excludes credential values, lease tokens, response versions and expiry.
Changing values permits rotation across a wait. Changing the source or
contract requires the original profile for recovery.

[Admission](../../internal/engine/admission.go) checks the execution identity's
exact `use` scopes before reporting missing bindings. The scheduler checks
again on submission and scope changes. The [authorization fence](../../cmd/nebula/execution_access.go)
rechecks the original principal against current policy through the durable
append. Binding scopes for that check are transient; the journal already
has the logical requests. A resource grant covers the whole resource,
including the secret files it exposes. It cannot authorize an independent
request for one of those secrets.

After authorization, the [worker](../../internal/local/bindings.go) prepares
the input tree and opens one [session](../../internal/secrets/session.go) per
attempt. It validates expansion before any lookup and resolves each
logical secret once. Only the worker handling the attempt needs the
credential sources. Each [provider operation](../../internal/provider/client.go)
runs a fresh, explicitly granted process with bounded private stdout and
discarded stderr. Providers are separate from step handlers. See the
[protocol and conformance guide](../../examples/providers/README.md#write-a-provider).

The [lease watcher](../../internal/secrets/lease.go) starts during acquisition.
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
The [linter](../../internal/lint) visits each reachable source once for both
diagnostics and potential grant requirements. It uses esbuild to strip types
and Sobek's module parser to follow lexical bindings, SDK imports and immutable
aliases. It does not infer demand through arbitrary functions. The `dev`
loop uses the same diagnostics without collecting grant requirements.
Editor and CI type checking use `tsc` separately. Normal execution skips
this analysis.

The compiler emits an in-memory source map without source contents. It
ignores input map directives and decodes the generated map on the first
runtime failure with a stack. [Diagnostics](../../internal/orchestration/diagnostics.go)
translate native Sobek frames to original, one-based UTF-16 locations and
omit SDK and generated frames. Mapping happens after the engine records or
compares the error, so a change in line numbers cannot break replay.

### Development replay

The [development adapter](../../internal/orchestration/dev.go) binds the same
entry, promise pump and module loader as production. Its private SDK
captures the authored stack at task construction, before `await` can
discard the caller. First demand associates that site with an invocation
ID. The normal bundle has no capture hook. [Watch mode](../../internal/dev/watch)
polls only the entry, imported files, relevant package manifests and
specified fixtures. A fresh VM per pass resets shared handles, cursors,
virtual time and user state. Interactive commands reuse the compiled program.

The [read-only loader](../../internal/history/readonly.go) reads journal events,
private checkpoints and optional input in one SQLite transaction. It uses
the recovery checkpoint verifier and validates any reconstructed input
against the exact Sobek fingerprint. A live WAL needs its existing index.
The [recording](../../internal/dev/recording) projects the validated trace into
declarations, requests, turn boundaries and delivery batches. It folds
joined completions together, skips physical retries and excludes sibling
outcomes drained after the root failed. The tape stays local and private.

The [driver](../../internal/dev/run.go) never calls `Run.Execute`. It compares
the authored graph, command digests, wait parameters, retry and recovery
policies and placement, excluding host-resolved environment pins. A batch
is usable only if the corresponding requests are still pending. The
journal stores steps, timers, signals and children in separate lists.
A dispatch mixing kinds cannot prove the original interleaving, so it
ends reuse. At the first difference the driver permanently switches to
[fixture replies](../../internal/dev/fixtures.go) for that pass. There is no
fallback to an agent, provider, filesystem handler or child supervisor.

The [virtual clock](../../internal/dev/clock.go) orders ready replies by deadline
then dispatch order and uses the engine's backoff calculation. It measures
the simulated suffix, not historical wall time. It does not model worker
capacity, run admission, concurrency permits or process duration. Use the
production scheduler in a capacity study for those questions. Development
comparison deliberately permits edited source, while recovery still checks
the exact fingerprint and journal before authorizing effects.

### How the Go CLI executes a pipeline

1. [Compile](../../internal/orchestration/compile.go) bundles a `.ts` or `.js`
   project with the [embedded SDK](../../internal/orchestration/sdk.ts) using esbuild's
   Go API. It emits a script so the engine does not depend on Sobek's experimental
   ESM loader. Check types separately with `tsc --noEmit`.
2. [Run](../../internal/orchestration/run.go) creates a fresh Sobek VM and invokes
   the default export with a JSON input. A task memoizes its promise on first
   demand. A step request queues a name and a JSON payload, returning a pending
   promise to the SDK. No live JS objects cross into handlers.
3. The [engine](../../internal/engine/engine.go) validates the graph, grants and JSON
   inputs before dispatch. A lone command can run inline. Overlapping dispatches
   share a [FIFO queue](../../internal/engine/workers.go) with at most `--jobs` active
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

The [Node entry point](../../sdk/index.ts) and the CLI use the same [task resolver
and definitions](../../internal/orchestration/sdk.ts). The resolver owns lazy demand,
sharing, dependency edges and promise resolution. The host supplies the
current pipeline scope, records graph changes and handles JSON requests.
In Sobek a fresh VM owns the resolver and Go provides these hooks.
`@nebula/sdk/testing` is available only in Node.

The [test adapter](../../sdk/testing.ts) gives each `simulate` call a fresh resolver,
mock registry and call history. `AsyncLocalStorage` tracks the run and parent
pipeline across `await`. A [per-run weak map](../../sdk/runtime.ts) binds even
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

### Lazy calls and native `await`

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
is blocked because its input failed. In the [inline version](../../ARCHITECTURE.md#one-build-two-checks),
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
