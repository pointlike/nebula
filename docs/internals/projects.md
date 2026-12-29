# Projects and delivery

[Documentation](../README.md) · [Architecture](../../ARCHITECTURE.md) · [Project guide](../guides/projects.md)

How Nebula pins code, checks permissions and records events before acknowledging them.

## Projects, revisions and catalog launches

A project groups explicitly named entry points. Its identity is independent
of a checkout path. A pipeline is `(project, key)`; a revision is immutable;
a run is one execution. Ordinary `run` and `run --remote` do not require
registration. [Project loading](../../internal/project/project.go) tracks only the
manifest and the transitive static imports, using one confined root. A local
watcher and remote `publish` feed the same [catalog](../../internal/catalog/).
The watcher checks file identity, size and timestamps once per second and
never requests execution.

Publication compiles the complete batch before starting a write transaction.
The coordinator recompiles the exact submitted closure without a filesystem,
checks the compiler/SDK digest and evaluates declarations under an interrupt
deadline with no handler hooks. It reads [metadata](../../internal/orchestration/metadata.go)
from the default export without invoking the pipeline or its group selector.
The [input schema](../../internal/orchestration/inputs.ts) is copied and frozen at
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

The [launch endpoint](../../cmd/nebula/catalog.go) resolves a member revision,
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

## Identity and access

Standalone execution and local history inspection rely on OS file access.
The [coordinator](../../cmd/nebula/server.go) adds an authenticated boundary around
the same engine. A fresh loopback coordinator can trust local clients.
With `NEBULA_TOKEN` or persistent local sign-in, API requests resolve to a
named account, bootstrap administrator or optional shared runner.
Agent, webhook and source endpoints each have their own credentials.
Restricted accounts have an explicit route
set; instance-wide diagnostics, trigger administration, project configuration
and arbitrary submissions belong to administrators.

[`POST /auth/setup`](../../cmd/nebula/access_http.go) requires the configured
administrator token, or both a loopback connection and a loopback host
when no token is configured. The [setup transaction](../../internal/access/auth.go)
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

[Accounts](../../internal/identity/) use independently salted PBKDF2-SHA256 hashes
with 600,000 iterations. The coordinator admits two concurrent password
operations separately from execution capacity. Hashing runs outside the
write lock. Self-service changes require a browser session and the current
password. The transaction rechecks the principal under the lock and revokes
all of that user's credentials with the password update. A credential is
32 random bytes; the database stores its SHA-256 digest, revocation ID, owner, purpose
and expiry. Browser sessions use HttpOnly, SameSite cookies, Secure on TLS;
bearer and cookie credentials are distinct. Mutations require an action
header. [OpenID Connect](../../internal/oidclogin/) uses discovery, a reusable key
cache, S256 PKCE, a nonce and one-use browser-bound state. Only the exact
verified issuer and subject of a provisioned account can start a session.

The [access service](../../internal/access/) compiles additive grants and direct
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

## Triggers and durable delivery

The [trigger store](../../internal/trigger/) sits above the run scheduler. A trigger
creates **a new run**, even when the event is another run's completion. It
doesn't consume a worker permit, resume a waiting VM or introduce a new engine
event. A project may declare triggers in `nebula.ts`. The coordinator derives
the declarations from the submitted project closure, validates targets and
static inputs, and reconciles code-owned names in the same transaction that
publishes the project's pipelines. Dashboard definitions are independent.
The mutable identity owns pause state, version and next occurrence. Immutable
configuration snapshots refer to a shared, pinned project program only when
they require a JavaScript callback.

Four producers write the same [delivery inbox](../../internal/trigger/delivery.go):

- One timer sleeps until the earliest `next_at` in a partial index. An edit
  wakes it. A bounded batch computes due slots outside the write transaction;
  each update compares both the configuration version and the old deadline.
  The new deadline and all selected occurrences commit together. The original
  interval anchor survives delayed processing and restarts.
- A [webhook](../../cmd/nebula/triggers.go) authenticates the exact request bytes
  before parsing JSON. Git adapters normalize payloads locally. Admission
  verifies that the authenticated trigger version is still active, resolves
  a member revision and records the event before replying. Concurrent retries
  with a shared key only increment a duplicate count.
- A [shared source](../../internal/trigger/ingest.go) accepts a versioned external
  envelope or a provider webhook. It records a receipt and fans out to active
  subscriptions of that event type. Only the shared normalized event is stored.
- A terminal journal append projects a catalog run's ID, status and end time.
  A [SQLite](../../internal/trigger/schema.go) or [PostgreSQL](../../internal/trigger/postgres.go)
  trigger matches completion subscriptions
  and inserts downstream deliveries in that transaction. This also covers
  cancellation of a sleeper and failed initialization before the first event.
  Checking the project graph on edits, including paused edges, rejects cycles.

Each delivery pins its configuration and target revision at receipt. A single
[dispatcher](../../cmd/nebula/automation.go) reads pending work in order, skipping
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

## The event delivery contract

A named [source](../reference/events.md) accepts events. A **trigger**
subscribes to a source and maps matching events to a pipeline. Multiple triggers
can share one source. The [single-trigger webhook](../guides/automation.md)
remains available for simpler uses. There are two extension points:

| Integration | Where it runs | What the author supplies |
| --- | --- | --- |
| Pure adapter | Restricted project VM | A declarative verification policy, selected non-secret headers, a typed event decoder and routing helpers. Go verifies the original bytes before calling the decoder. |
| External producer | The user's application, script or separate service | Whatever reads the upstream system, plus a call to publish an event. The producer owns its libraries, credentials, connections, offsets and acknowledgements. |

Broker clients and protocol-specific consumers belong in independent
repositories and packages. Neither the coordinator nor an execution agent
loads them. A polling script and a long-lived subscriber use the same HTTP
contract; neither needs an agent registration, a worker slot or a run token.

### Durable handoff (v1)

The endpoint and its write-only credential identify one source. The sender
provides a stable event ID, a type and JSON data, for example:

```json
{"id":"release-184","type":"release.published","data":{"version":"6.17"}}
```

The project defines the accepted event types and runtime validation. The
sender cannot select a pipeline, set execution policy or request host access.
The [source endpoints](../../cmd/nebula/sources.go) authenticate independently of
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

### Packaging and testing

Use a relative import or a [package](../reference/sdk.md)
for pure adapters and a plain HTTP client or the [Node connector](../../sdk/connector.ts)
for producers. A package can expose a pure project entry point and a
separate executable or library for I/O. Resolve and pin the pure entry's
static closure at publication; only the external process installs client
dependencies. The typed `emit(event)` helper uses the same [public wire
contract](../reference/events.md) as producers in any other language.

`simulateSource` and `simulateEvent` exercise normalization and routing with
fixtures. [Producer tests](../../sdk/connector.test.ts) exercise lost receipts,
partial page retries and backpressure. [Ingress](../../cmd/nebula/sources_test.go)
and [store tests](../../internal/trigger/ingest_test.go) cover credentials, concurrent
duplicate IDs, revision pinning, independent fan-out, capacity and retention.
