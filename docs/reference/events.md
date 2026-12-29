# Events and delivery reference

[Documentation](../README.md) · [Automation](../guides/automation.md) · [Signals](../guides/signals-and-events.md)

| POST endpoint | Credential | Successful response (`202`) |
| --- | --- | --- |
| `/v1/sources/{id}/events` | Dedicated source bearer token | `receiptId`, `status` |
| `/v1/sources/{id}/webhook` | Custom provider's source credential | `receiptId`, `status` |
| `/hooks/{id}` | Direct trigger's webhook or Git credential | `deliveryId`, `status` |
| `/api/signal` | Coordinator identity with `signal` permission | Message `id`, `status` |

Copy a source or hook URL from its **Endpoint** in the
[automation dashboard](../guides/automation.md). Use HTTPS outside loopback,
send `Content-Type: application/json` and keep credentials out of payloads
and logs. Source and hook credentials are write-only. They grant no access
to the catalog, test fixtures, history or management API. The project
controls routing, revisions and execution policy.

## Producer protocol v1

Send `POST /v1/sources/{id}/events` with `Authorization: Bearer <token>`.
The URL identifies the source. The body identifies one event within it:

```json
{"id":"release-184","type":"release.published","data":{"version":"6.17"}}
```

Send a UTF-8 JSON object up to 1 MiB with exactly these fields, once each:

| Field | Requirement |
| --- | --- |
| `id` | Stable, nonblank string, at most 256 UTF-8 bytes. Avoid NUL for PostgreSQL compatibility. |
| `type` | Matches `^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$` and the source's allowed event types. |
| `data` | Any JSON value accepted by the source decoder. |

### Receipts and retries

Both source endpoints use the same receipt protocol. A successful response
comes after commit:

```json
{"receiptId":"rcpt_…","status":"accepted"}
```

A retry of the same event returns the original `receiptId` with
`"status":"duplicate"`. A receipt confirms ingestion even if no route
matches. Check **Activity** for subscription results and downstream runs.

| HTTP | Meaning and action |
| --- | --- |
| `202` | Validate the receipt ID and `accepted` or `duplicate` status before acknowledging upstream. |
| `400` | Check the UTF-8 JSON envelope, event ID and required provider headers. |
| `401` | Verify the current credential, signature or signed timestamp and the coordinator's secret variable. |
| `404` | Check the source ID and endpoint kind (`events` or `webhook`). |
| `409` | The ID already identifies different content. Recover the original request; use a new ID only for a new event. |
| `413` | The request exceeds 1 MiB or the normalized event exceeds the source byte limit. Reduce the payload. |
| `422` | The event type, decoder or signal route rejected the event. Have an administrator try **Dry run** and check the target. |
| `429` | The source or its decoders are at capacity. Honor `Retry-After`. |
| `503` | The source is paused, temporarily unavailable or waiting for a signal target to start. Honor `Retry-After`. |

After a lost response, retry the same ID and serialized content, including
field order within `data`. A poller advances its cursor only after **every
event on the page** has a receipt. Keep retries within the retention window.
An authenticated, identical retry can recover a retained receipt even
while the source is paused or full.

`maxPendingEvents` (default 10,000) and `maxPendingBytes` (default
67,108,864) in the coordinator's `--config` bound pending events and
normalized bytes per source. Several subscriptions to one event count
once. See [configuration](configuration.md) for deployment settings.

### Node producer

Keep the connector, upstream dependencies, credentials and cursor in the
producer process, outside the project VM. Supply the full source URL and
the token without the `Bearer` prefix:

```ts
import { connect, type Emit } from "@nebula/sdk/connector"

type Events = { "release.published": { version: string } }
function publish(emit: Emit<Events>, id: string, version: string) {
  return emit({ id, type: "release.published", data: { version } })
}

const client = connect<Events>({
  url: process.env.NEBULA_SOURCE_URL!,
  token: process.env.RELEASE_KEY!,
})
const receipt = await publish(client.emit, "release-184", "6.17")
```

`emit(event, { signal })` accepts an `AbortSignal`. It retries network
failures, timeouts, HTTP `408`, `429` and `5xx` with the same serialized
bytes. Defaults: `maxAttempts: 3` total (range 1–10), `timeoutMs: 10000` per
attempt, including receipt reads. A `Retry-After` over 30 seconds goes
straight back to the caller. Inspect `ConnectorError.code`, `retryable`,
`status` and `retryAfterMs` when available. A malformed receipt leaves the
event unacknowledged.

In a test, pass a fake to the same producer function and route its captured
events through the [example project](../../examples/sources/nebula.ts):

```ts
import { fakeConnector } from "@nebula/sdk/connector"
import { simulateEvent } from "@nebula/sdk/testing"
import app from "./examples/sources/nebula.ts"

const fake = fakeConnector<Events>()
await publish(fake.emit, "release-184", "6.17")
const result = simulateEvent(app, "releases", fake.events[0])
// Both announce and stable match.
```

See the [lost-response and partial-page tests](../../sdk/connector.test.ts).

## Custom webhook sources

Post the provider's original JSON (up to 1 MiB) to
`/v1/sources/{id}/webhook`. The coordinator authenticates the request before
calling the adapter. Define it in a relative TypeScript module, as in
[forge.ts](../../examples/sources/forge.ts):

```ts
import { defineWebhookProvider } from "@nebula/sdk/project"

export const forge = defineWebhookProvider<{ push: { sha: string } }>({
  name: "Forge",
  authentication: { type: "hmac", header: "X-Forge-Signature", prefix: "sha256=" },
  deliveryId: "X-Forge-Delivery",
  eventType: "X-Forge-Event",
  normalize({ event, body }) {
    if (event !== "push") return null
    if (!body || typeof body !== "object" || !("after" in body) ||
        typeof body.after !== "string") throw Error("Missing commit")
    return { type: "push", data: { sha: body.after } }
  },
})

export const repo = forge({ secretEnv: "FORGE_KEY" })
```

Register `sources: { repo }` in `nebula.ts`. Subscribe with
`repo.on("push", build, { input: e => ({ revision: e.sha }) })`.
Returning `null` acknowledges and ignores an unrelated event.

- `deliveryId` names a required, single-valued header. Its value follows
  the event ID limits above. If you configure `eventType`, send that
  header exactly once with a nonempty value. `headers: ["X-Org"]` exposes
  selected metadata as `headers["x-org"]`. Select up to 32 extra,
  non-secret headers; send each at most once.
- `authentication: "hmac"` defaults to `X-Nebula-Signature: sha256=<hex>`.
  Compute HMAC-SHA256 over the exact request bytes. Set `prefix: ""` for
  bare hex or `encoding: "base64"` for standard padded Base64.
- To require a Unix-seconds timestamp, add
  `timestamp: { header: "X-Time", toleranceSeconds: 300 }` to the HMAC
  object. Sign `timestamp + "." + rawBody`. Allowed skew defaults to
  300 seconds (range 1–86,400).
- Delivery IDs and routing headers are outside the HMAC. Base authorization
  on signed content. Other policies are `"bearer"` and
  `{ type: "token", header: "X-Secret" }`. Use a distinct secret per source.

On retry, authenticate with current credentials and preserve the original
delivery ID, body, event and selected headers. For a retained receipt the
coordinator compares the header selection in effect at first acceptance,
even if it has since changed. A changed original value returns `409`.

## Direct trigger hooks

Send up to 1 MiB of UTF-8 JSON to `POST /hooks/{id}`. The generic webhook
passes the body through as pipeline input unless the trigger supplies a
static value or mapping.

| Trigger | Authentication | Delivery and event headers |
| --- | --- | --- |
| Generic bearer | `Authorization: Bearer <token>` | Optional `Idempotency-Key` |
| Generic HMAC | `X-Nebula-Signature: sha256=<hex>` | Optional `Idempotency-Key` |
| GitHub | `X-Hub-Signature-256: sha256=<hex>` | `X-GitHub-Delivery` and `X-GitHub-Event` |
| GitLab | `X-Gitlab-Token: <token>` | `Idempotency-Key` or `X-Gitlab-Event-UUID`, plus `X-Gitlab-Event` |

Compute HMAC-SHA256 over the exact body bytes. Delivery IDs are at most
256 UTF-8 bytes. On commit, `202` returns `{"deliveryId":"evt_…","status":"accepted"}`.
**Direct hooks deduplicate by key alone.** Reuse on the same trigger returns
the original ID with `duplicate` and increments the duplicate count, even
if the body changed. Without a key, every generic request creates a delivery.

For `400`, check JSON, provider payload and delivery/event headers. `401`
indicates a bad or missing credential, `404` an unknown hook and `413` an
oversized body. For `409`, check whether the trigger is paused or changed
during submission. On `503` (including temporary lookup failure), honor
`Retry-After` and retry with the same key.

## Direct signals

`POST /api/signal` requires `X-Nebula-Action: schedule`, coordinator
authentication when enabled and `signal` permission on the target pipeline.
Use a [scoped source route](../guides/signals-and-events.md) for an external
producer that should only send a particular signal.

```json
{"run":"release-42","name":"review.completed","key":"v1.0","id":"event-1","data":"approved"}
```

- The envelope is limited to 80 KiB. Signal names follow the event type
  grammar above. Run IDs, keys and message IDs must be nonblank, NUL-free
  strings of at most 256 UTF-8 bytes each.
- Keep `data` within 64 KiB of compact UTF-8 JSON including quotes, without
  expanding `<`, `>` or `&`. A run accepts up to 256 messages and 1 MiB
  of data over its lifetime, including consumed messages.
- `id` is scoped to the run. Resend the same bytes on retry. Only one
  message can claim a given `(run, name, key)`.

| HTTP | Meaning and action |
| --- | --- |
| `202` | Durable handoff. `{"id":"event-1","status":"accepted"}` or the same ID with `duplicate`, even after consumption. |
| `400`, `422` | Check the envelope, then the message fields and JSON data. |
| `401`, `403` | Check authentication, action header and pipeline grant. Scoped callers also get `403` for unknown runs. |
| `404`, `405` | Administrators see `404` for an unknown run. Shared runner credentials cannot signal (`405`). |
| `409` | Conflicting ID, occupied or expired key, or closed run. Check the original ID and target address. |
| `413` | The envelope, message or lifetime inbox limit was exceeded. |
| `503` | Inbox unavailable. Retry with the same ID and content. |

A **routed signal** uses the source response codes. The decoder must produce
exactly `{runId, key, data}`. The project fixes the target pipeline and
signal. The signal joins receipt admission, so rejection also prevents
subscription deliveries for that event. A launch awaiting its first journal
entry returns `503` with `Retry-After`. An unknown or out-of-scope run,
failed launch, closed address or inbox limit returns `422`.

## Delivery states and retention

| State | What to check in **Activity** |
| --- | --- |
| `pending` | Check capacity and whether the trigger is paused. |
| `filtered` | Check the event type, repository, branch or tag and `when` predicate. |
| `invalid` | Open the diagnostic. Check mapping, pipeline inputs, revision and execution access. |
| `submitted` | Follow the run link to see how execution finished. |

**Replay** requires an active trigger and a completed delivery. Schedules
are replayable. For other triggers opt in with `keepPayload: true` or
**Store event payloads for replay** before delivery. Replay uses the original
trigger version and target revision for that route only. It can repeat
effects; it skips source ingestion, signal delivery and other subscriptions.

By default Nebula clears processed payloads. A source stores the normalized
event while deliveries need it. Retention for replay is selected per
subscription. Run inputs remain private in the journal even when payload
retention is off.

`settings.deliveryRetentionDays` in the [coordinator declaration](../operations/administration.md)
sets the retention and deduplication window (default 30 days, range 1–3650).
The hourly sweep skips pending requests. Once a record expires, reusing
the key can create a new run.
