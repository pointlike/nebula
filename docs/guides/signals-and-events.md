# Wait for signals and route events

[Documentation](../README.md) · [Automation](automation.md) · [Event delivery](../reference/events.md)

Use a signal when a test service, reviewer or other external system needs
to answer a running pipeline. A message goes to one **run ID, signal name
and key**. Give each request a fresh key within that run and signal name.
To start a new run from an event, [create a trigger](automation.md).

## Try a review locally

The [release pipeline](../../examples/signals/release.ts) logs the address
a real review request would carry, then waits up to 48 hours for a decision.
From the repository root, use a fresh database and run ID:

```sh
nebula run --db review-demo.db --id release-42 examples/signals/release.ts
nebula signal --db review-demo.db --id event-1 --key v1.0 \
  --data '"approved"' release-42 review.completed
nebula resume --db review-demo.db --id release-42 examples/signals/release.ts
```

The result is `{"version":"v1.0","outcome":"ready"}`. To try `"rejected"`,
start a fresh run and use its ID in all three commands. In `nebula signal`,
`--id event-1` identifies the message for retries; `release-42` is the run
to wake. `--data` takes JSON, including the quotes around a JSON string.

`nebula serve --db review-demo.db` can resume matching standalone runs
automatically. For a coordinator run, omit `--db` on `signal` and select
the same `--server URL` or `NEBULA_SERVER` as for `launch`. The caller needs
the `signal` grant on the target pipeline. For HTTP clients, see
[direct signals](../reference/events.md#direct-signals).

## Define a wait

```ts
import { pipeline } from "@nebula/sdk"
import { signal } from "@nebula/sdk/events"

const tested = signal("tests.finished", value => {
  if (typeof value !== "boolean") throw new TypeError("Expected a test result")
  return value
})

export default pipeline("release", async () => {
  const result = await tested({ key: "build-42", timeout: "6h" })
  if (result.status === "timeout") return "expired"
  return result.data ? "ready" : "failed"
})
```

In a real integration, use a step to send `run.id` from `@nebula/sdk/events`
and the request key to the service. `run.id` is available while executing a
named run. An answer can arrive before that step returns. Once a run has
started, its durable inbox holds early messages until the matching wait.

- Calling `tested(...)` creates a [lazy task](../concepts/pipelines-and-tasks.md).
  Awaiting the same task twice shares its resolution. Use `all([a, b])`
  for concurrent waits with distinct addresses.
- `timeout` is required and starts on first demand. A message accepted
  **strictly before** the deadline wins, even if recovery happens later.
  When only waits remain, the VM exits and releases the worker. Close
  mutable workspaces first. The deadline runs independently of the active
  execution timeout.
- The result is `{ status: "received", data }` or `{ status: "timeout" }`.
  The synchronous signal decoder runs **after consumption**. If it throws,
  the task rejects and the address is spent. To reject bad data before
  acceptance, validate it in a source decoder too.
- Retry with the same message ID and content. Conflicting reuse and a
  second message to one address are rejected. Only started, nonterminal runs
  accept new messages. A rerun gets its own inbox.

**Run details** shows the name, key, deadline and outcome. Keep secrets
out of keys. Message data stays private for recovery even with `--previews`.
Anything the pipeline then logs, returns or passes to steps follows the
usual visibility rules. **Insights** lists summed signal wait time separately
from execution and queue time.

## Route a source to a wait

Give an external reviewer a dedicated source credential. The
[example project](../../examples/signals/nebula.ts) validates `review.finished`
and maps `{ runId, version, decision }` to `{ runId, key: version, data: decision }`.
The project fixes the pipeline and signal name:

```ts
export default project({
  name: "signals",
  pipelines: { release },
  sources: { reviews },
  signals: { result: reviews.route("review.finished", release, reviewed) },
})
```

A producer with this credential can address runs of the configured pipeline.
Have the review service authorize the decision and verify the run and
version before sending it.

With port 7331 free, start the example in the background:

```sh
export REVIEW_KEY="$(openssl rand -hex 32)"
nebula serve --project examples/signals --db signals-demo.db &
coordinator=$!
```

Open [the dashboard](http://127.0.0.1:7331) and copy the endpoint from
**Sources → reviews** into `NEBULA_SOURCE_URL`. In the same shell, run
`nebula launch --server http://127.0.0.1:7331 signals/release`, set `RUN` to
the returned ID and send the decision:

```sh
curl "$NEBULA_SOURCE_URL" -H "Authorization: Bearer $REVIEW_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"id":"review-32","type":"review.finished","data":{"runId":"'"$RUN"'","version":"v1.0","decision":"approved"}}'
```

The coordinator wakes the run automatically. Check the receipt in
**Activity** and follow the run to see `ready`. Stop the demo with
`kill "$coordinator"` when done.

Each event type can have one signal route alongside ordinary `.on`
subscriptions. If the signal cannot be accepted, the whole new event fails.
For `503` just after launch, honor `Retry-After` and retry the same ID
and content. For `422`, check the decoder, target pipeline, run ID and
[inbox limits](../reference/events.md#direct-signals).

**Still waiting after a receipt?** Check the exact address in **Run details**.
A wrong key can be accepted as an early message. Use a new event ID to
send a corrected message.

## Test both outcomes

Inject an answer at a virtual time relative to the start of the run. Omit
`signals` to test the full timeout. The [example tests](../../examples/signals.test.ts)
also check a reply for the wrong version.

```ts
import { mock, simulate } from "@nebula/sdk/testing"
import release, { reviewed } from "./examples/signals/release.ts"

const result = await simulate(release({ version: "v2" }), {
  runId: "release-42",
  overrides: [mock("log", null)],
  signals: [{ signal: reviewed, key: "v2", after: "2h", data: "approved" }],
})
// result.output: { version: "v2", outcome: "ready" }
```
