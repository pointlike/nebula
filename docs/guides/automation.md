# Automate a pipeline

[Documentation](../README.md) · [Projects](projects.md) · [Event delivery](../reference/events.md)

A trigger starts a new run on a schedule, webhook, Git event, pipeline
completion or shared source event. To continue a run that's already waiting,
[send a signal](signals-and-events.md).

## Schedule a release in the dashboard

Start the [catalog project](projects.md) from the repository root, or use
the coordinator you already started for that guide:

```sh
nebula serve --project examples/catalog --db catalog-demo.db
```

1. As an administrator, open [the dashboard](http://127.0.0.1:7331) and
   select **Triggers → New trigger**. Name the trigger `release-check`.
2. Choose `catalog/release`, select **Interval**, enter `1m` and set
   the release parameters. Review **Next 5 runs** and click **Create trigger**.
3. Open the trigger. Follow a delivery to its run, then **Pause** the
   trigger when you're done. The same database preserves definitions,
   upcoming occurrences and delivery history across restarts.

Each delivery records the trigger version and target revision on receipt.
**Follow current** resolves the pipeline's current revision at that point;
**Pin** always selects one digest. New publications leave pending deliveries
on their recorded revision. Runs use the pipeline's queue, priority,
concurrency policy and host grants.

### Timing and missed runs

- **Interval** measures elapsed time from activation. A slow run doesn't
  move the next slot. Use `1s`–`36500d` in whole milliseconds, for example
  `15m` or `1d` (24 hours).
- **Cron** takes minute, hour, day of month, month and day of week. Use
  lists, ranges, steps, three-letter month or weekday names and Sunday `0`
  or `7`. If both day fields are restricted, either can match. Set an IANA
  timezone such as `Europe/Warsaw` or use UTC. A skipped local minute never
  fires; a repeated one fires twice at separate instants.
- **Upcoming** groups active schedules by start time in the browser's
  timezone. Filter for collisions today, tomorrow or over the next seven
  days. Dense days show the first 300 distinct times. Worker availability
  determines when the work starts.

After downtime, `missed` controls which occurrences to submit:

| Policy | Occurrences |
| --- | --- |
| `latest` (default) | The most recent missed slot. |
| `all` | The most recent `limit` slots in chronological order (default 10, maximum 100). |
| `skip` | Only the latest slot, and only if at most one second late. |

Pausing a trigger defers pending deliveries and excludes new events.
Resuming schedules from now, skipping the paused period. Changing timing
resets the schedule; editing inputs alone preserves the next slot. Deleting
a trigger marks its unsubmitted deliveries `invalid` with `Trigger removed`.
Submitted runs continue.

## Connect a webhook or Git repository

Set a distinct secret per endpoint in the **coordinator** environment
before startup. Enter its variable name, such as `RELEASE_KEY`, in the
trigger. If the dashboard says **Missing**, set the variable and restart.

For one pipeline, create a bearer webhook on `catalog/release` and leave
the request body as the input. Copy the trigger's **Endpoint** into
`HOOK_URL`. In the sending shell, set `RELEASE_KEY` to the same value:

```sh
curl "$HOOK_URL" -H "Authorization: Bearer $RELEASE_KEY" \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: release-123' \
  -d '{"revision":"v1.2.3","arch":"arm64"}'
```

Follow the returned `deliveryId` in **Activity**. See
[direct trigger hooks](../reference/events.md#direct-trigger-hooks) for
signatures, Git headers and retries.

For GitHub or GitLab, choose push, tag or pull/merge request. Filter by
repository and branch or tag; `*` matches across `/`. Pull requests match
the target branch. Deleted refs and unrelated events are filtered. Code
mappings receive normalized fields and the original `body`. To build the
event's commit, pass its SHA to a trusted checkout step. Receiving the event
leaves published definitions and application source unchanged.

## Keep triggers in `nebula.ts`

Import each pipeline directly from its entry file as a unique default
export. Put this `nebula.ts` beside a copy of
[release.ts](../../examples/catalog/release.ts) in a fresh directory:

```ts
import { project, schedule, git } from "@nebula/sdk/project"
import release from "./release.ts"

export default project({
  name: "catalog",
  pipelines: { release },
  triggers: {
    nightly: schedule("0 2 * * *", release, {
      timezone: "Europe/Warsaw", input: { revision: "main", arch: "arm64" },
    }),
    tag: git.tag(release, {
      provider: "github", secretEnv: "RELEASE_KEY", repository: "org/repo",
      tags: ["v*"], input: event => ({ revision: event.commit.sha }),
    }),
  },
})
```

As an administrator, use `nebula publish DIR` or watch with
`nebula serve --project DIR --db automation-demo.db`. Only `nebula.ts`
reconciles code-owned triggers. Remove a declaration and republish to
delete it. Names are unique within the project; publishing preserves pause
state. Edit dashboard-created triggers in the dashboard.

The [automation example](../../examples/automation/nebula.ts) includes
schedules, a signed webhook and both Git providers. Its scheduled jobs need
no process or filesystem grants. For hooks, set the corresponding
`RELEASE_KEY`, `GH_KEY` or `GL_KEY` before starting the coordinator.
`when` and `input` callbacks must be synchronous and cannot call handlers
or access the host.

Use `onSuccess(source, target, options)` or `onCompletion(source, target, options)`
to launch independent runs in the same project. `event.run` contains `id`,
`project`, `pipeline`, `revision` and `status` (`passed`, `failed` or
`canceled`). Cycles are rejected even through paused triggers. To share
typed outputs and one history, [compose pipelines with `await`](../concepts/pipelines-and-tasks.md).

### Check execution access

On a managed coordinator, triggers honor service account bindings. For
`execution identity or revision not authorized`, compare the target digest
with the bound revision. Have an administrator review any new code before
updating the binding.

Without a binding, `system:automation` needs explicit machine access, for
example `nebula grant system:automation use pool:general`. This grants access
across unbound automated pipelines. Restrict who can publish to those
pipelines and grant only the required [machines and resources](../operations/access.md).
Shared runner credentials cannot administer triggers, test them or read their history.

## Share one event across pipelines

Declare a source in `nebula.ts` to share an endpoint, decoder and receipt.
The [sources example](../../examples/sources/nebula.ts) routes release
notifications to `notify` and stable versions to `build`. A second source
uses a [custom webhook adapter](../../examples/sources/forge.ts). See the
[producer protocol](../reference/events.md#producer-protocol-v1) for
limits, retry rules and the Node connector.

Stop the previous demo or choose a free port. For a local trial, generate
separate credentials and start the example in the background:

```sh
export RELEASE_KEY="$(openssl rand -hex 32)" FORGE_KEY="$(openssl rand -hex 32)"
nebula serve --project examples/sources --db sources-demo.db &
coordinator=$!
```

Open **Sources → releases**. In the same shell, set `NEBULA_SOURCE_URL`
to the endpoint shown there. Send this request twice:

```sh
curl "$NEBULA_SOURCE_URL" -H "Authorization: Bearer $RELEASE_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"id":"release-184","type":"release.published","data":{"version":"6.17"}}'
```

Both responses have the same `receiptId`. Open the receipt to see separate
deliveries for `announce` and `stable`. With a fresh ID and `6.17-rc1`,
only `announce` should launch a run. Stop the demo with `kill "$coordinator"`.

The example's decoder validates `version` before admission. A TypeScript
event map gives compile-time types; `events: ["release.published"]` restricts
event names at runtime. Use functions to validate incoming data too:

```ts
import { source } from "@nebula/sdk/project"
import build from "./build.ts"

const releases = source({
  secretEnv: "RELEASE_KEY",
  events: {
    "release.published"(data) {
      if (!data || typeof data !== "object" || !("version" in data) ||
          typeof data.version !== "string" || !data.version) throw Error("Expected a version")
      return { version: data.version }
    },
  },
})

const stable = releases.on("release.published", build, {
  when: release => !release.version.includes("-"),
  input: release => ({ revision: `v${release.version}` }),
})
```

Register `sources: { releases }` and `triggers: { stable }` in the project.
The callbacks receive decoded data. Omit `input` to pass it through.
Declared input objects reject extra keys at every level, so use a mapping
to select just the fields the pipeline accepts. A decoder error rejects
the event; a mapping error affects only that subscription. A source may
also [route a signal](signals-and-events.md) to an existing run.

Pause a source to stop new intake while accepted deliveries continue.
Pause a subscription to defer its pending deliveries and skip new events
on that route. Republishing under the same names keeps addresses and pause state.

## Test a mapping and trace deliveries

Check a normalized event locally without starting a coordinator:

```sh
nebula check examples/automation --trigger publish \
  --event '{"body":{"action":"publish","revision":"v1.2.3"}}'
```

In a Node test at the repository root, use the [testing helpers](testing.md):

```ts
import { previewSchedule, simulateTrigger, simulateSource, simulateEvent } from "@nebula/sdk/testing"
import automation from "./examples/automation/nebula.ts"
import app from "./examples/sources/nebula.ts"

const { publish, nightly } = automation.triggers
const result = simulateTrigger(publish, { body: { action: "publish", revision: "v1.2.3" } })
// { status: "matched", input: { revision: "v1.2.3" } }
const slots = previewSchedule(nightly, { from: "2027-01-01T00:00:00Z", count: 5 })

const fixture = { type: "release.published", data: { version: "6.17" } }
const decoded = simulateSource(app.sources.releases, fixture)
const routed = simulateEvent(app, "releases", fixture)
if (routed.status === "accepted") console.log(routed.triggers, routed.signals)
```

`previewSchedule` returns `Date` values strictly after `from`. Node and Go
share [calendar tests](../../internal/schedule/testdata/slots.json); their
timezone data versions can differ. `simulateTrigger` uses the locally
imported pipeline schema.

- **Dry run → Run test** checks the saved definition and its target
  revision, including defaults. Edit an example or load a retained event.
  Retained source events are already normalized, so testing one skips
  the decoder. A test records no deliveries, starts no runs and sends no
  signals. A signal preview checks the route without looking up a live run.
- **Activity** shows deliveries, signals and receipts with no routes.
  Filter by project, source, trigger or outcome, or search for an event,
  delivery or run ID. From a run, click its status and follow **Source**
  back to the delivery.
- **Replay** creates a real delivery for just that route. It uses the
  original trigger version and pipeline revision and can repeat effects.
  Review [delivery states and retention](../reference/events.md#delivery-states-and-retention)
  before enabling payload storage.
