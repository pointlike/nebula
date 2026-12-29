# Check and debug a pipeline

[Documentation](../README.md) · [CLI reference](../reference/cli.md) · [Testing](testing.md)

Use `check` to find declaration and grant problems. Use `dev` to try
branches, failures and timeouts with simulated replies. Run these examples
from the repository root with `nebula` on your `PATH`. Both commands work
without Node.js, a coordinator or a worker.

## Check a file or project

```sh
nebula describe examples/catalog/release.ts
nebula check examples/catalog/release.ts --input '{"rollout":25}'
nebula check examples/manifest.ts --file README.md
nebula check examples/automation --trigger publish \
  --event '{"body":{"action":"publish","revision":"v1.2.3"}}'
```

`describe` shows input types, bounds, defaults and an example invocation.
Use `--module-root DIR` for a single file that imports above its directory.
Without a path, both commands load the current project's `nebula.ts` or
`nebula.json`.

`check` inspects static imports, declarations, declared inputs, schedules,
source policies and completion cycles. For a `nebula.ts` trigger, supply
the **normalized event** its mapping expects. A filtered event or a target
pinned to a catalog revision prevents validation against the local input
schema (`NB2003`). See [Automation](automation.md).

The restricted VM evaluates declarations and the requested mapping.
Pipeline bodies and steps stay idle. `check` reads supplied extension
bundles and `--bindings` configuration and checks their commands. It never
resolves credentials, opens the `--file` input or creates an artifact store.

### Read the diagnostics

```sh
nebula check --format plain examples/release.ts
nebula check --format github examples/ci.ts
nebula check --json examples/automation
```

`plain` gives editor-friendly paths. `github` emits escaped GitHub Actions
annotations. `--json` writes an array to stdout (`[]` when clean), with source
paths relative to the module root. Lines and UTF-16 columns start at one;
zero means no position was available. **Warnings are advisory. Errors exit 1.**

```text
build.ts:5:3  warning NB1001: Discarded lazy Task will never run
  5 │   log("ready")
    │   ^
  Use await, return it, or pass it to a step, pipeline, child(), all(), or settled().
```

- For `NB1001`, use `await log("ready")` to run the task. Also check for tasks
  used as values, unjoined maps, unavailable globals and invalid bindings.
- `NB1010`: a map callback can receive extra arguments. Pass
  `item => sha256(item)` to `map`, `mapSettled` or an array's `.map()`.
- `NB2001` covers loading and validation errors, including extension and
  binding setup. `NB2002` identifies missing local grants. Check again with
  the [grants](../reference/cli.md) you intend to use.

The checker follows static imports and named re-exports in local files and
captured packages. Wrappers, dynamic references and unknown callback arities
can hide problems. With development dependencies installed, run `npm run check`
for full TypeScript checks. Runtime errors from `nebula run` include original
`.ts` or `.js` locations when available.

## Try a different outcome

```sh
nebula dev examples/release.ts --fixtures examples/workflows/release.json
```

The [scenario](../../examples/workflows/release.json) approves a
[release](../../examples/release.ts) and simulates publication. At `dev>`,
try these commands in order, using the invocation numbers in your trace:

```text
signal 6 "reject"
reset
fail 7 disk unavailable
```

Rejection skips `publish`. `reset` restores approval so you can test the
publish error. Each command runs the orchestration again. Editing the entry,
an import or the fixture starts a fresh pass with overrides and time cleared.

| Prompt command | Effect |
| --- | --- |
| `mock 2 "one\ntwo"` | Supply a JSON result for a step or child, e.g. `readText` in [manifest.ts](../../examples/manifest.ts). |
| `fail 2 busy` | Fail one attempt. A retry can take another reply. |
| `signal 3 "sam"` | Answer a local wait. This never signals a real run. |
| `advance 1m` | Advance sleeps, retry backoff and signal deadlines. |
| `input {"channel":"canary"}` | Restart with new input and clear overrides. |
| `reset`, `reload`, `quit` | Restore the scenario, recompile from disk, or exit. |

For a timer example, run `nebula dev examples/events.ts`. Enter `advance 1m`,
`advance 5s`, then `signal 6 "sam"`. The first page expires and Sam answers
the second at 65 seconds of virtual time.

`dev` computes `sha256` and `lineCount` in memory and discards `log` messages.
File reads requested by steps, commands, workspaces, extensions and child
runs need replies. You can try these paths without grants, credentials or
an artifact store.

## Save a scenario

Use `--fixtures FILE` with up to 8 MiB of JSON. For example, save this as
`targets.json` and run `nebula dev examples/check-targets.ts --fixtures targets.json --once`:

```json
{
  "steps": {
    "check-linux": [{ "error": "busy", "exitCode": 75 }, { "output": null }],
    "exec": { "output": null }
  }
}
```

The [target checks](../../examples/check-targets.ts) retry on exit code 75.
The other target uses the `exec` reply. A fixture may also include `input`,
`"signals": {"review": {"timeout": true}}` and
`"children": {"checks": {"missing": true}}`.

- Choose one reply: `output` (any JSON), `error` (nonempty message),
  `missing: true`, or `timeout: true` for signals. A step error can also
  include an integer `exitCode` from 1 to 255.
- A single reply repeats. A nonempty array supplies a finite sequence in
  dispatch order, counting retries. Steps match by display name first, then
  handler. Signals and children match by name. `missing` or an exhausted
  sequence pauses the call even if a handler reply or built-in is available.
- `--once` runs one pass. `--json` implies `--once` and writes a report.
  Both skip sleeps and retry delays. Use `timeout: true` to simulate a
  signal timeout; an unanswered wait needs a reply. Errors and missing
  replies exit nonzero. A missing reply gives `status: "waiting"`; loading
  a bad recording or fixture gives `status: "failed"`, `calls: []` and `error`.
- Each pass has a five-second wall-clock budget (`--timeout`) and a limit of
  100,000 invocations. For placement and queueing, see [Simulation](simulation.md).

## Debug a recorded run

Use trusted code and a private database. The edited pipeline receives the
recorded values, even when the terminal hides them.

```sh
work=$(mktemp -d)
nebula run --file README.md --db "$work/runs.db" --id manifest-1 examples/manifest.ts
nebula dev examples/manifest.ts --from manifest-1 --db "$work/runs.db"
```

`--from` reads one local SQLite snapshot at startup (`--db` defaults to
`runs.db`). It reuses matching deliveries, including failures, in recorded
order. Use the owning parent ID; children replay at the parent boundary.

Edit the pipeline and look for the first changed invocation, location and
reason. A different input, dependency, request, interactive override or
ambiguous delivery order ends reuse **for the rest of that pass**, including
pending siblings. Fixture sequences start at that point. For durable recovery,
use [resume](../concepts/durability-and-replay.md) with the original code and grants.

`--input` takes precedence over fixture `input`, then the verified recording
or defaults. If the recorded input is unavailable, supply the original JSON
bytes with `--input`. Replay hides the result and original error text by
default. `--show-values` reveals them and small call inputs and results
(up to 16 KiB each).

### Share a regression case

After `quit`, export a template to a new file:

```sh
nebula dev --from manifest-1 --db "$work/runs.db" --export-fixtures "$work/case.json"
```

The export keeps public names in dispatch order within each sequence,
generic failures, successful `null` replies and signal timeouts. Other replies
become `missing`. It omits inputs, keys, logs and private payloads. Fill in
synthetic values and add retry attempts as needed. Reuse step replies in Node
with [fixtureMocks](testing.md). The [Linux example](../../examples/linux/README.md)
shows two snapshots and a mutable workspace in one fixture.
