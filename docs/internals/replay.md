# Replay and recovery

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Durability and replay](../concepts/durability-and-replay.md)

A run journal preserves the order in which the pipeline sees results. These notes cover local recovery, retries and waits.

The [engine](../../internal/engine/engine.go) takes a callback that advances the
orchestrator one turn, a registry of handlers and an optional [history
interface](../../internal/engine/history.go). The engine and scheduler rely only on the Go standard library.
The [journal](../../internal/history/) and Sobek adapters depend on the engine,
independently of each other.

Each named run is an ordered stream of events. The [trace](../../internal/engine/trace.go)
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

The [checkpoint adapter](../../internal/history/checkpoints.go) stores recovery
payloads in one row per delivery in the same transaction as the journal
entry. The journal records each result's length and SHA-256 digest so recovery
can split the row and verify every result before use. Failure text is also
checkpointed. Inspection reads the journal and optional previews without
loading checkpoints.

During early development Nebula ships a single [SDK](../../internal/orchestration/modules.go)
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

The CLI pins the absolute `--allow-read` and local `--artifacts` paths,
process and network grants, and sorted host overrides. With S3 it pins the
store namespace in place of the local cache path. The relative path passed
to `snapshot(path)` determines the step input hash. Replay verifies the
recorded tree in the store without hashing the live checkout again.

## Selective reruns

A rerun is a new root execution. Its immutable `started` record names the
exact source attempt, the original family root, the mode and the canonical
selection. `run_attempts` indexes those links without walking an ancestor
chain. The coordinator reserves the source in the submission transaction,
before acknowledging admission; standalone execution pins it at `started`.
Retention keeps the source while the new run can still demand work from it.
Completed attempts own their replay checkpoints and artifact references.

The [planner](../../internal/engine/rerun_plan.go) inspects the terminal trace
and walks reverse data and control edges. A changed input invalidates a
nested pipeline's body. A changed member invalidates its enclosing result
and consumers while leaving independent siblings eligible. Failed or
incomplete work, waits, children and mutable scopes cannot supply results.
Indeterminate effects rule out selective execution.

The [engine](../../internal/engine/rerun.go) checks the source fingerprint and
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
authenticates its resolved JSON. A [diagnostic](../../internal/engine/diagnostic.go)
uses those inputs under a synthetic root with no pipeline continuation.
Selected commands enter normal admission independently and settle before the
root completes. Diagnostics have their own trace and logs, but never enqueue
pipeline completion triggers, including on failure before `started`.

## Interrupted attempts and idempotency

An authorization may have produced an external effect even when the journal
contains no outcome. [Reconciliation](../../internal/engine/receipt.go) checks the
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

An [OS ownership lock](../../internal/history/owner.go) prevents a second local
process from interpreting a still-running attempt as interrupted. One lock
covers the coordinator's entire inbox; standalone runs lock only their own
ID for the active segment. Process death releases the lock. SQLite sequence
checks still fence each new decision, including the recovery and its next
authorization. Neither a heartbeat nor the existence of a lock file alone
grants ownership.

The [handler key](../../internal/engine/identity.go) is lowercase hex SHA-256 of
`nebula:step:v1`, the run ID and the decimal invocation ID, separated by NUL
bytes. Named local and remote handlers derive it on demand, without a new
database read or a key in the journal. Ordinary uncached commands receive
`NEBULA_IDEMPOTENCY_KEY`. Cacheable commands keep a stable environment.
External systems choose how long to retain keys and how to deduplicate
concurrent requests. [Simulation](../../examples/recovery.test.ts) discards the
mock result at the same boundary and exposes the same key.

## Timers, retries and wake-ups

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

The [scheduler](../../internal/engine/scheduler.go) owns a min-heap of deadlines,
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

The optional [wake-up service](../../cmd/nebula/serve.go) selects due runs for its
exact host profile. It sleeps until the earliest deadline, checking once a
second for new earlier ones. It compiles the [saved sources](../../internal/orchestration/portable.go)
in memory and verifies the definition, input, grants and waiting version before
starting the VM. Only command-line flags grant capabilities. Since there is no
live project directory to scope the build cache, automatic wakes bypass it.
Competing services can read the same row, but only one can commit the next
`fired`, `signaled` or `child_completed` event and remove the wake-up. A later suspension creates a new row.

## Structured child runs

The [SDK](../../internal/orchestration/scheduling.ts) resolves direct task inputs
before sending `{target, args}`. `target` is a one-based ordinal assigned
while evaluating module-level pipeline declarations in the pinned bundle.
Registration closes before orchestration starts. Two helpers can have the
same display name. No name lookup, filesystem read or cross-project launch
is involved. A child gets its own VM and the definition fingerprint includes
depth, bundle, input and host grants. The root is at depth zero; the limit is 32.

A [child invocation](../../internal/engine/child.go) is a wait, with no attempt
or agent reservation. Its ID is `child-` plus lowercase hex SHA-256 of
`nebula:child:v1`, parent run ID and decimal invocation ID separated by NUL
bytes. This namespace is reserved. The [journal](../../internal/history/children.go)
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

The [coordinator](../../cmd/nebula/children.go) admits unowned requests from that
index. A durable submission owns each admitted child through recovery.
Siblings can share one verified compilation. Authorizations use the original
actor, execution identity, catalog scope and revision under current policy.
The child chooses its own run policy. Only root runs count toward catalog
launch statistics and publish completion events. A parent waiting solely on
children leaves a wake row with a far-future deadline and releases its VM,
run gate and capacity. Completion, cancellation or another due wait drives
the next continuation. Attached clients wait through child-only suspensions.

The [standalone supervisor](../../internal/orchestration/children.go) drives the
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

## Durable signals

A [signal](../guides/signals-and-events.md) is a lazy task addressed by
`(run, name, key)`. A named run may register one wait and accept one message
per address, in either order. The application supplies a synchronous decoder.
The [review example](../../examples/signals/) treats a human decision as an ordinary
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
