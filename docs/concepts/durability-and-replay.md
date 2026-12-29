# Durability and replay

[Documentation](../README.md) · [Pipelines and tasks](pipelines-and-tasks.md) · [CLI reference](../reference/cli.md)

Give a run a unique ID and a database to keep its history across process
exits. Choose the next action based on what happened:

| Situation | Action |
| --- | --- |
| A run is waiting or its process stopped | `resume` the same run, or let `serve` wake due runs |
| A step returned a known, temporary failure | Configure `retry` on that step |
| A dispatched step has no recorded outcome | Check for external effects before allowing recovery |
| You want to execute work again after a run finished | Preview a new attempt with `rerun --dry-run` |

## Record, inspect and resume

From the repository root, try the [manifest pipeline](../../examples/manifest.ts)
with a fresh ID:

```sh
nebula run --db demo.db --id first examples/manifest.ts
nebula inspect --db demo.db --id first
nebula resume --db demo.db --id first examples/manifest.ts
```

The first command plans two archive names. `inspect` shows
the JSON trace: invocation IDs, dependencies, attempts, outcomes and errors.
Timestamps are Unix microseconds; `queueUs` and `durationUs` are durations
in microseconds. The final command returns the same result without logging
again.

`run` can create the SQLite file. Omit both `--db` and `--id` for an
in-memory run. `inspect`, `resume`, `rerun`, local `signal`, `insights`
and `compare` require an existing file.

### What replay needs

`resume` runs the TypeScript control flow again. It delivers recorded
outcomes in the original **delivery order**, even when workers finished
in a different order. New work can start once replay catches up.

- Supply the original entry, module root, JSON input and host grants.
  `--allow-read` and `--artifacts` must resolve to the original absolute
  paths. `resume` verifies completed snapshots in the store without reading
  the directory again. Missing or corrupt objects stop replay. For a tree
  of runs, resume the root.
- A named standalone run saves the reachable sources and input in a
  checksummed checkpoint. Manual `resume` reads the local entry and local
  helpers again, using the saved package sources even if `node_modules`
  has changed or disappeared. Editing executable code can invalidate
  the compiled bundle's fingerprint.
- Keep the original CLI binary for pending workflows. Different builds
  can embed different SDKs even if `nebula version --json` matches.
  Verify replay before upgrading.
- Keep the original `--extension` bundles, including fixtures, and
  `--bindings` contracts, even for a completed run. Values can rotate
  behind the same selectors. A replayed step uses its recorded result
  without fetching credentials.

**Keep the database private.** It contains source, inputs, resolved
arguments, results, errors and logs. `--previews` exposes small inputs,
outputs and failures in the dashboard (up to 16 KiB each), including command arguments.
Logs stay visible without previews. Capture stops at 1 MiB or 8,192 writes
per execution; local terminal output continues. Remote log streaming is
best effort. See [Storage](../operations/storage.md).

## Resume automatically

The [reminder](../../examples/reminder.ts) sleeps for five seconds.
Start it with a fresh ID:

```sh
nebula run --db reminders.db --id break-1 examples/reminder.ts
nebula serve --db reminders.db
```

When only timers or external waits remain, a named run saves its deadlines,
releases its VM and exits successfully with `status: "waiting"`. `reason`
identifies a sleep, retry, signal or child; `wakeAt` uses Unix microseconds.
In scripts, use [`--json`](../reference/cli.md) to distinguish waits from results.

`serve` picks up due work even if started after the deadline. After the
reminder appears, stop it with Ctrl+C and retrieve the result:

```sh
nebula resume --db reminders.db --id break-1 examples/reminder.ts
```

You can also skip `serve` and use `resume` manually. Before the deadline
it reports the wait; after the deadline it continues the run. An unnamed
run waits in the current process and its `--timeout` includes that time.
Close mutable workspaces before suspending.

**Match the launch grants exactly**: `--allow-read`, `--artifacts`,
host and container permissions, network access, `--environment` overrides,
extensions and bindings. A grant-free service wakes only grant-free runs.
Use `--allow-exec` only with trusted pipelines and databases.

Automatic wakes use the saved sources and input. In standalone mode
(without a listener), `serve` wakes one run at a time and bypasses the
project cache. The shorter of the run and service timeouts applies to
each wake; both default to 30 seconds.

## Wait and retry

Use `sleep` for a durable delay and `retry` for operations you can safely
repeat. Save this as `report.ts`:

```ts
import { pipeline, sleep, step } from "@nebula/sdk"
import type { Artifact } from "@nebula/sdk/build"
import { log } from "@nebula/sdk/steps"

export const capture = step<string, Artifact>("snapshot", {
  retry: { attempts: 4, delay: "1s", backoff: "exponential", maxDelay: "3s" },
})

export default pipeline("report", async () => {
  await sleep("5m")
  const tree = await capture(".")
  await log(`Captured ${tree.digest}`)
  return tree
})
```

```sh
nebula run --db reports.db --id report-1 \
  --allow-read incoming --artifacts objects report.ts
nebula serve --db reports.db --allow-read incoming --artifacts objects
```

Put the report in `incoming/` before the timer expires. If the directory
is missing, Nebula retries the snapshot after 1, 2 and 3 seconds. Only a
successful snapshot reaches `log`. Shared consumers see the same attempts;
`catch` receives the final error. Stop `serve` with Ctrl+C after the run
finishes, or [test the wait](../guides/testing.md) using virtual time.

`step`, `extension` and `exec` accept the same retry policy:

- `attempts` counts the first call (1–1,000). Steps default to one call.
  `delay` defaults to zero and `backoff` to `"constant"`. Durations use
  whole milliseconds or strings such as `"1.5s"` with `ms`, `s`, `m`, `h`
  or `d` units.
- `jitter: true` spreads each wait over the upper half of the capped delay.
  For this example the first wait would be 500–1,000 ms and the third
  1,500–3,000 ms. Replay uses recorded deadlines.
- Omit `when` to retry ordinary handler and process failures.
  `when: { exitCodes: [75] }` matches only that process exit.
  `when.kinds` can include `"handler"`, `"process"` or both. With both
  kinds, `exitCodes` narrows only process failures. Lists must be nonempty
  with distinct entries; valid exit codes are 1–255.
- Success (including `false`), cancellation, timeouts, invalid inputs or
  results and unknown outcomes never trigger ordinary retries. Mutable
  workspace commands don't support retries.

### Handle a step failure

Use `isStepError` on a caught value or a failed `settled` outcome.
For example, `diff` exits with code 1 when files differ:

```ts
import { isStepError, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"

export default pipeline("compare", async () => {
  try {
    await exec("diff", { argv: ["diff", "expected", "actual"], input: snapshot(".") })
    return { changed: false }
  } catch (error) {
    if (!isStepError(error) || error.kind !== "process" || error.exitCode !== 1) throw error
    return { changed: true, step: error.step, attempt: error.attempt }
  }
})
```

`exitCode` is optional. `attempt` starts at one, or zero if execution never
started. A `"queue-timeout"` occurs waiting for authorization; a `"timeout"`
occurs during execution. Ordinary handler errors have kind `"handler"`.
A failed `child()` reports a separate run failure to its parent, so
`isStepError` returns false there.

## Recover an interrupted step

A crash after dispatch can leave an operation completed externally with
no result in the journal. **Check the external system before repeating the
effect.** Inspect the agent, attempt history, recovery policy and recovery
count with `nebula inspect`.

Nebula first looks for the original result. A verified agent receipt wins.
If the outcome remains unknown, `recovery: "stop"` (the default) prevents
another attempt. For repeatable work, opt in on `step`, `extension` or `exec`:

```ts
import { step } from "@nebula/sdk"

// An installed handler that looks up a published revision by ID.
const lookup = step<string, string>("ci.lookup", { recovery: "repeat" })
```

`"repeat"` permits **one replacement per logical invocation** across all
restarts, with the original inputs and scheduling constraints. This allowance
is separate from retries and preemption. A second interruption stops recovery.
Cancellation, invalid results and lost mutable workspaces don't qualify.

For an external effect, use a service that deduplicates requests and returns
the original result. Pass the step's idempotency key to that service,
for example in an `Idempotency-Key` header:

| Handler | Where to read the key |
| --- | --- |
| Go | `engine.IdempotencyKey(ctx)` |
| Process extension | `idempotencyKey` in the request |
| `exec` without a `cache` declaration | `NEBULA_IDEMPOTENCY_KEY` |

The key derives from run ID and invocation ID. It survives retries, restarts
and agent changes. Two calls with identical inputs have distinct keys.
Use unique run IDs across databases that contact the same service.
Anonymous runs have no durable key. Cacheable commands (even with cache
bypassed) and workspace operations receive no injected key.

A second process cannot take over a live standalone run or coordinator.
The coordinator checks interrupted submissions and remote receipts at
startup. The dashboard's **Resume** action can recover eligible local
steps from the saved submission; outstanding remote attempts require the
startup check.

## Rerun a pipeline

`rerun` starts a **new attempt** from a finished root run. It loads the
recorded code, inputs and limits, and creates a fresh ID, history and
signal inbox. Supply the original host grants. Preview the impact first:
steps that run again can repeat external effects.

```sh
nebula rerun --db demo.db --steps 6 --dry-run first
nebula rerun --db demo.db --steps 6 --id repeat-linux first
```

Find invocation IDs in `inspect` or the dashboard step inspector. In the
manifest example, selecting the first archive's `log` (#6) reuses the
other archive's log result (#7) and repeats the final message (#8).

| Selection | Work performed |
| --- | --- |
| Default | Every step reached by the new execution |
| `--failed` | Steps whose final attempt failed, plus downstream work |
| `--steps 6,7` | Selected invocations, plus downstream work |
| `--steps 6,7 --only` | Isolated diagnostics using each step's own recorded arguments |

`--db` defaults to `runs.db`; omit `--id` to generate an ID. The JSON
`--dry-run` plan explains each `run`, `reuse` or `skip` decision on the
source graph. Downstream work includes data dependencies and control
flow such as `await`. New results may change branches. Nebula checks
commands against the new execution and verifies inherited results and
artifacts. **Reused** steps link to the source and use no worker slot.
Timers, signals, children and mutable workspaces start fresh. Unknown
execution outcomes block selective reruns.

`--only` runs real commands with normal scheduling and retries. Each step
gets its original inputs, even if another selected step produced them.
Steps need a recorded command and must be outside a mutable workspace.
Diagnostics appear in global history and by ID. They don't continue the
pipeline, fire completion triggers, affect success rates or change recent
launch results. A diagnostic run cannot itself be a rerun source.

On a coordinator, administrators can rerun from the dashboard or use
`nebula rerun --remote --failed ID` with an optional `--server URL`.
The dashboard's **Attempt** menu switches between retained attempts.
Current permissions and pipeline settings must allow a launch.
`POST /api/rerun` accepts `{"source":"ID","mode":"selected","steps":[3,4],"dryRun":true}`.
Modes are `all`, `failed` and `selected`; only `selected` takes `steps`
and optional `only`. Omit `dryRun` to launch, optionally supplying `id`.
`GET /api/attempts?id=ID` lists visible attempts chronologically.
