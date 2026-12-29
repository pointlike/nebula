# Scheduling and leased execution

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Distributed execution](../operations/distributed-execution.md)

How a coordinator makes placement decisions and recovers work after an agent disconnects.

The [per-run engine](../../internal/engine/scheduler.go) owns graph transitions,
deadline heaps and the single VM goroutine. The [global scheduler](../../internal/scheduler/)
owns resources across all runs. Standalone runs keep the inline and local FIFO
paths until a step declares scheduling metadata. The [coordinator](../../cmd/nebula/coordinator.go)
shares one scheduler across submissions and timer wakes. It has an embedded
agent and can add outbound workers. One coordinator owns a fleet at a time.
SQLite uses local ownership locks. PostgreSQL allows standbys to replace
the owner without changing the execution model.

## Active-passive coordination

In [shared mode](../../deploy/README.md), PostgreSQL holds the journal, pipeline
catalog, scheduling controls, policies, identities, delivery receipts and
attempt ledger. There is still just one scheduler. Only the ready leader
accepts application traffic. A [replica](../../cmd/nebula/replica.go) keeps its
listener and a small control pool across leadership changes. Each term
creates new workers, routes and database handles. Standbys refresh presence
and try to acquire leadership once a second.

1. **Elect.** The [primary](../../internal/postgres/election.go) owns time. A
   promotion takes a schema-specific transaction advisory lock, claims an
   expired five-second lease with a random owner and increments its epoch.
   The election record commits with that change. Renewal once a second can
   extend only the current, unexpired term. It uses a separate connection
   so even a busy scheduler can renew.
2. **Fence.** Every store writer uses a [guarded transaction](../../internal/postgres/driver.go).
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

The [PostgreSQL journal](../../internal/history/postgres.go) keeps original event
and checkpoint bytes. It shares sequence checks, replay, group commits and
domain types with SQLite. The stores implement dialect-specific queries and
triggers; the driver handles parameter binding. A transactionally updated
revision replaces SQLite's connection-local change detector. No pipeline
VM, handler or object transfer holds the leadership lock while doing work.

Election assumes one authoritative PostgreSQL primary. Surviving a database
failover without losing acknowledged commits requires synchronous replication
and exclusion of the old primary. Two independently writable copies cannot
fence each other.

## Live administration

The [administrative SDK](../../internal/orchestration/admin.ts) has its own entry
point and [local evaluator](../../internal/orchestration/admin.go). The CLI bundles
static relative imports and evaluates the module in a restricted VM without
workflow or host hooks. Only normalized data crosses the management API.
Workflow publication cannot apply it. Database connectivity, TLS, identity
bootstrap, secrets, worker capabilities and hard execution ceilings remain
deployment inputs.

The dashboard, CLI and declarative client share the [planner](../../internal/admin/plan.go)
and [coordinator commit path](../../cmd/nebula/management.go). A plan binds the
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

[Registration](../../cmd/nebula/agent_registry.go) exchanges an invitation bound to
one worker ID and pool for a worker-generated credential. Consuming the token,
checking capacity and recording the identity are one transaction. Only
credential digests are stored on the coordinator. Connection setup verifies
the current registration under the hub lock. Moves and revocations require
an idle, drained or offline generation; disabling closes placement but allows
already authorized results to return. Retired IDs cannot fall back to shared
credentials. Project pool restrictions narrow existing execution permissions,
which are checked again at the durable authorization boundary.

## Admission and fairness

The coordinator saves a submitted module graph, input and grant profile before
replying. Admission bounds active VMs including group waiters. The
[launch resolver](../../internal/catalog/configuration.go) supplies both previews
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

On [restart](../../cmd/nebula/restart_test.go), read the accepted IDs and journal
tails, excluding sleepers. Inspect interrupted histories one at a time and
restore outstanding remote permits before starting any VM. If the backlog
exceeds `maxRuns`, admit permit owners first, preserving order within each
class. Only these owners may temporarily exceed a reduced `maxRuns`: otherwise
every slot could wait for a permit held by a run that cannot enter. Load each
remaining pinned program only as a slot opens.
The remaining queue holds IDs and event kinds; the journal owns the payloads.

On [shutdown](../../cmd/nebula/shutdown_test.go), close admission and readiness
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

[Selection](../../internal/scheduler/select.go) compares priority class first
(critical, ordinary, idle), then weighted virtual service between queues.
An assignment charges its dominant fraction of metered agent resources in
core equivalents, divided by queue weight. This approximates fairness by
requested capacity per start, not historical wall-clock usage. Within a queue,
ordinary priority rises one level every 30 seconds up to high. Least-recently
served run and submission order break ties. Backfill can skip a large request;
after eight other starts or 30 seconds, a feasible non-idle request can collect
capacity on one agent. Impossible requests never reserve a machine. The
[policy tests](../../internal/scheduler/policy_test.go) inject virtual time into the
production selector. `go test ./internal/scheduler -bench Fanout -benchmem`
measures wide batches with no permit, one permit and four interleaved permits.

[Placement](../../internal/scheduler/placement.go) filters handler, pool, OS, arch,
labels, workspace ownership, drain state and resources. A matching preferred
CPU allocation and recently verified artifact locality break placement ties.
Locality hints are bounded and advisory; input verification remains mandatory.
A workspace retains its registration generation and disk high-water mark
until cleanup. Other resources return on each completion. Reusing an agent
name never transfers ownership of a directory.

The [coordinator](../../cmd/nebula/execution_access.go) intersects the execution
account's `use` grants with project and pipeline boundaries. Each scoped
run receives exact agent IDs and assigned pools, including configured
offline workers. A nil scope is unrestricted; an empty scope denies all.
The embedded `local` registration follows the same checks. Named credentials
establish machine identity; shared enrollment cannot satisfy a restricted
run. `manage` permits drain and resume without implying `use`. Queue weights,
labels and workspace affinity never expand permissions.

The [scheduler](../../internal/scheduler/scope.go) checks scope in memory during
admission, placement, backfill, preemption and stale-offer handling. Policy
edits refresh live scopes. A forbidden pool or revoked workspace pin fails
with `agent_access`; eligible offline workers can still reconnect. A root
run group may supersede another pipeline's runs only with operator authority
over that pipeline.

## Authorization and recovery

1. Commit `ready` with inputs identified by digest. A [lease](../../internal/scheduler/session.go)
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
   completions. After coordinator restart, [recovery](../../internal/cluster/recovery.go)
   restores permits for outstanding remote receipts across the inbox before
   admitting new work. It accepts only matching, unexpired receipts.
   Replay never infers success from a timeout. An unresolved authorization
   needs an explicit, unspent repeat policy or recovery stops. This includes
   a crash between authorization and actual start. Lost mutable state cannot
   be reconstructed. A rejected receipt fences that token in the private
   lease ledger; expiry or a generation renewal cannot turn invalid evidence
   into permission to repeat.

The [transport adapter](../../internal/cluster/protocol.go) uses v5 or v6 JSON on
an authenticated outbound WebSocket, with bounded best-effort logs and a
priority control channel. Heartbeats are sent every five seconds when idle;
the reconnect grace is 30 seconds. An offer contains placement metadata.
Only the accepting connection receives command input with `start`.
[Archive transfers](../../internal/cluster/archives.go) require agent authentication,
`X-Nebula-Agent` and `X-Nebula-Attempt`. The active assignment permits its
input tree and at most one upload for a declared output. Completion, release,
cancellation or lease expiry stops issuance of new grants. Recovered
receipts grant none.
Receivers verify size and SHA-256 before atomic publication. The coordinator
assigns pools and limits advertised handlers to its grants. Workers and
publishers remain trusted within their execution domain. Neither Sobek nor
a working directory is a sandbox.

### Remote process handlers

The [registration filter](../../internal/cluster/extensions.go) intersects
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
deadline. The [projection](../../internal/fleet/extension_impact.go) removes every
handler of the selected bundle from the chosen providers for the window.
It preserves their remaining capacity and replays all captured demand,
including unrelated pipelines competing for the same resources. Usage is
by logical handler name, not a reconstruction of past installed versions.

### Remote file bindings

[Registration](../../internal/cluster/bindings.go) intersects v6 worker pins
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
The [forecast](../../internal/fleet/binding_impact.go) removes one logical
capability on the selected workers, preserving the rest. The model
does not infer a provider-wide failure or resolve credentials. A stale
pin cannot contribute matching capacity even in the baseline.

### Fleet membership and maintenance

The [handshake](../../internal/cluster/negotiation.go) advertises a build manifest
in the v5 registration envelope. Both ends verify the highest common
protocol. A peer without a manifest can speak only v5. Neither version
changes the authorization, receipt or epoch rules. v6 adds a health
sample to `ready` and heartbeats: state and spool directory write probes,
pending receipt count and client certificate expiry. The probes run
independently of the socket writer. Registration counts receipts during
the replay scan; completion and acknowledgment update the count.

The [hub](../../internal/cluster/fleet.go) persists effective registrations and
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
The [hub combines](../../internal/cluster/fleet_action.go) manual drain,
quarantine, connection health and recovery into the hard gate. It
restores holds before accepting work and registers new capacity closed.
Batch updates publish all effective gates in one scheduling pass.

`maintenance` is a live observation. A disconnect, stale health sample,
active reservation, pin, pending assignment, unresolved recovery or
unverified receipt blocks it. After a completion, the hub waits for a
subsequent spool report. Legacy v5 can confirm transport liveness but
cannot report its spool or prove a build identity.

### Rolling upgrades and forecasts

The [planner](../../internal/fleet/plan.go) sorts remote IDs, skips verified
targets and counts those agents toward minimum availability. It compares
wire ranges, storage and history epochs separately. A version string
alone never establishes a new release contract. Installation and binary
provenance belong to the deployment system.

The [rollout](../../internal/cluster/rollout.go) freezes the selected IDs,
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
The [replay](../../internal/fleet/plan_projection.go) starts empty and removes a
batch for the entire window. It reports stalled pipelines separately from
duration percentiles. More than 256 batches, 250,000 items per pass or
two million overall omit projections with a warning. A forecast never
authorizes a change.

### Live adoption

The agent persists its highest accepted epoch before becoming ready. It
rejects an older welcome or a control frame from a different epoch. On
disconnect it retains running processes for up to 15 seconds while trying
to reconnect. A same-session reconnect can resume the existing reservation.
After a promotion, the agent presents its running tokens separately from
completed receipts.

The [new leader](../../internal/cluster/adoption.go) matches a token against both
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

## Resource enforcement and preemption

[Linux process quotas](../../internal/local/governor_linux.go) use delegated
cgroup v2 controllers. Minima are reserved globally. Locally, an elastic
command may borrow spare CPU up to its preference. Shrinks must succeed before
the next process is created inside its cgroup. Disk and ungoverned executors
use admission accounting. A critical reserve remains available even when
ordinary work is queued.

Ordinary reprioritization never interrupts effects. Explicit restartable
[preemption](../../internal/scheduler/preemption.go) cancels one physical attempt,
retains capacity until its executor returns and records confirmed termination
as `preempted`. Only then may an immediate retry deadline release a new
attempt. Two preemptions per invocation are tracked separately from the retry
limit and backoff exponent. An ambiguous remote result cannot trigger this
path. Cooperative in-command checkpointing is future work.
