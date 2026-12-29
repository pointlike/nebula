# Run and publish projects

[Documentation](../README.md) · [Installation](../getting-started/installation.md) · [Dashboard](dashboard.md)

## Launch the catalog example

From the repository root, start a coordinator with the
[example project](../../examples/catalog/nebula.json). A fresh loopback
coordinator without `NEBULA_TOKEN` gives administrator access to anyone
who can reach it. Use [sign-in](../operations/access.md) on shared machines.

```sh
nebula serve --project examples/catalog --db catalog-demo.db
```

1. Open [127.0.0.1:7331](http://127.0.0.1:7331) and choose **Pipelines**.
2. Click **Run** next to `catalog/release`, set `arch` to `arm64` and click **Run pipeline**.
3. Open the log in the live run. The [pipeline](../../examples/catalog/release.ts)
   computes a build tag and logs a rollout plan. It needs no filesystem or process grants.

Open the pipeline's **Runs** page to see earlier launches. In a second
terminal, submit another run to the same coordinator:

```sh
export NEBULA_SERVER=http://127.0.0.1:7331
nebula pipelines
nebula launch --input '{"arch":"arm64","rollout":25}' catalog/release
```

`launch` returns the accepted run ID. Use `nebula explain RUN` to check
why a run is queued or waiting.

## Find a run in the catalog

The top links cover the workspace. Expand a project to narrow the view.
Press `/` or `Ctrl+K` (`⌘K` on Mac) and type `run catalog/release` to reopen
the form. Choose **Search all runs** for older matches. Press `?` for shortcuts.

- **Overview:** click a phase count, then **View all** to keep the filters
  in **Runs**. **Needs attention** highlights failures, interruptions,
  pending signals and worker contention across pages.
- **Run activity:** counts top-level catalog runs by completion time over
  6 hours, 24 hours or 7 days. Cancellations count toward the total and
  are excluded from the pass rate.
- **Pipelines:** filter by state or latest run status. Each strip shows
  up to 12 launches, newest on the right. Open a pipeline for up to 32
  completed launches in start order. Use the arrow keys to inspect a bar
  and `Enter` to open the run. Success rate and median duration use all
  retained passes and failures.
- **Runs:** search across pages, newest starts first. Filter by pipeline,
  trigger, time or revision prefix. Find child runs here or in the
  parent's **Lineage**.

**Queued** means the first step has yet to start. **Running** means work
is underway, even when other steps are queued. **Waiting** includes a run
that needs another worker after doing work, or is waiting for a signal,
timer, retry or child. Check **Infrastructure → Queues** for capacity and
**Agents** for worker availability.

Click the run status for timing. Parallel work counts once: two steps
running for ten seconds while another queues contribute ten seconds of
execution. Approval waits and retry delays add only to elapsed time.
`nebula inspect --db FILE --id RUN` reports `queueUs` and `executionUs`
in microseconds for local runs. `nebula explain RUN --json` includes the
coordinator phase and step counts. Display `phase` when present, falling
back to `status`. See the [dashboard guide](dashboard.md) for step details,
logs and estimates.

## Register a directory

`--project DIR` enables the coordinator on `127.0.0.1:7331` unless you set
`--listen`. Repeat `--project` for other projects. Put exactly one manifest
in each directory: `nebula.json` or [a TypeScript project](automation.md)
with `nebula.ts`. The catalog's JSON manifest is:

```json
{
  "name": "catalog",
  "pipelines": { "release": "release.ts" }
}
```

- List 1–256 entry files explicitly. The project name and pipeline keys
  form the launch address, `catalog/release`. Each matches
  `^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`.
- Keep entry paths and relative imports inside the project. Nebula rejects
  symlinks. Run `nebula check examples/catalog` to check the whole project.
- Nebula publishes on startup and watches the manifest and imported files.
  If a change fails, check the dashboard or coordinator log. The last good
  revision stays available. A launch or a matching trigger starts a run.
- Removing an entry stops watching it. To block new launches, disable or
  archive the published pipeline in **Settings**. Existing runs continue.

## Define the run form

Declare `inputs` once to infer the TypeScript parameter, validate launches
and generate the dashboard form. For example, save this as `plan.ts` and
add `"plan": "plan.ts"` to `pipelines`:

```ts
import { input, pipeline } from "@nebula/sdk"

export default pipeline("plan", async params => {
  const { revision, arch, debug, rollout } = params
  return { revision, arch, debug, rollout }
}, {
  title: "Plan a release",
  inputs: {
    revision: input.string({ default: "main", description: "Branch, tag or commit" }),
    arch: input.enum(["x86_64", "arm64"], { default: "x86_64" }),
    debug: input.boolean({ default: false }),
    rollout: input.integer({ default: 10, min: 0, max: 100, label: "Rollout (%)" }),
  },
})
```

Fields are required unless they have a default or `optional: true`. Omitted
optional fields without defaults stay absent. Unknown keys, wrong types,
out-of-range values and explicit `null` fail validation. Defaults apply
before the concurrency group and pipeline body, including in `simulate()`.
Without `inputs`, the editor accepts arbitrary JSON and defaults to `null`.

For nested JSON, add fields like these inside `inputs`:

```ts
release: input.object({
  branch: input.string({
    label: "Git branch", placeholder: "main", example: "release/1.2",
    minLength: 1, maxLength: 80, pattern: "^[a-zA-Z0-9._/-]+$",
  }),
  build: input.integer({ min: 1, default: 1 }),
}),
targets: input.array(input.enum(["linux", "macos", "windows"]), {
  minItems: 1, maxItems: 3, default: ["linux"],
}),
notes: input.string({ multiline: true, optional: true }),
```

`{"release":{"branch":"main"}}` supplies build 1 and the Linux target.
Defaults apply recursively to supplied objects, including objects in arrays.
Give an object `default: {}` when all required children have defaults and
you want them applied even if the object is omitted. Labels, placeholders,
descriptions and validated examples guide the form. Only `default` fills it in.

- `input.number` accepts finite numbers. `input.integer` accepts safe integers
  from −9,007,199,254,740,991 to 9,007,199,254,740,991. Bounds are inclusive.
- String lengths count Unicode code points. A `pattern` string supports
  literals, character classes, `.`, `\d`, `\w` and simple repetitions.
  Use `^` and `$` for a whole-value match. Anchor variable repeats and
  separate them with a literal outside the preceding class, as in
  `"^[a-z]+-[0-9]+$"`. Groups, alternatives, backreferences and lookarounds
  fail at definition time. See the [input tests](../../sdk/inputs.test.ts).

## Limit parallel work and time

The [target checks example](../../examples/check-targets.ts) combines a
nested form with `jobs: 2`, `timeout: "1m"` and `queueTimeout: "15s"`.

```sh
nebula describe examples/check-targets.ts
nebula run --allow-exec --artifacts ./objects examples/check-targets.ts
```

| Option | Limit |
| --- | --- |
| Pipeline `jobs` | Simultaneous physical steps (1–1,000,000). Timers, signals and retry delays use no slot. |
| Pipeline `timeout` | One execution turn, including queue time. Durable suspension ends the turn; waking starts a fresh budget. |
| Pipeline `queueTimeout` | Wait for the run's concurrency group and the default queue limit for each step attempt. |
| Step or `exec` `queueTimeout` | Time from ready to authorization. Overrides the pipeline queue limit. Expiry fails the request before it starts. |
| Step or `exec` `timeout` | Execution time from authorization. Each retry gets fresh execution and queue budgets. |

Use positive whole milliseconds such as `250`, `"1.5s"` or `"10m"` (maximum
36,500 days). Explicit `--jobs`, `--timeout` and authorized launch overrides
take precedence over definition defaults. Coordinator time limits, worker
capacity and concurrency permits still apply.

[Inline calls](../concepts/pipelines-and-tasks.md) share the run's limits.
A separate `child()` can narrow inherited job and time limits. Handle a
step timeout with `try`/`catch` or `settled`. Expiry of the whole turn
stops the run.

## Publish from the CLI

To manage revisions without a watched directory, stop the demo coordinator
and start it again with the same database:

```sh
nebula serve --listen 127.0.0.1:7331 --db catalog-demo.db
```

From a second terminal, publish a project or a single entry:

```sh
nebula publish examples/catalog
nebula publish --project tools --name checks examples/scheduling.ts
nebula launch catalog/release
```

`publish` defaults to the current directory. For a single file, `--module-root`
can widen the import root. Set `NEBULA_SERVER` or pass `--server URL` for
a different coordinator. [Publishers](../operations/access.md) need
permission on every pipeline they submit. Publishing `nebula.ts` requires
an administrator because it can configure automation and reference
coordinator credentials. Only administrators can publish to a pipeline
bound to a service account.

A revision captures the entry and its imported workflow code. `snapshot(path)`
reads live files under the coordinator's `--allow-read` root. For
[reproducible builds](builds.md), pin application inputs separately with
an immutable source reference.

### Choose a revision or repeat a run

- Publishing moves the current revision and preserves operator settings.
  **Revisions** shows the digest and publication history. With source access,
  compare an older revision to the current one. Administrators can choose
  **Make current** or run an older revision once with
  `nebula launch --revision DIGEST catalog/release`. Use the full 64-character digest.
- Opening a form pins the revision. If another publication arrives, check
  which digest the form shows. Non-admin launches require the current revision.
- **Settings** overrides the queue and priority in code. An administrator's
  explicit launch overrides take precedence. Saved launch parameters stay
  private in the journal even with previews off.
- On a finished run, **Rerun** previews what can be reused for all, failed or
  selected steps. **Run with changes** edits a copy. **Run latest** validates
  the saved input against the current revision. **Resume** continues the
  original run after checking its submission, history version, grants and
  outstanding authorizations. Waiting runs wake automatically. See
  [durability and replay](../concepts/durability-and-replay.md).
- Administrators can compare execution trends in [Insights](../operations/observability.md)
  or model capacity and failure scenarios in [Simulations](simulation.md).

### Launch over HTTP

List definitions with `GET /api/pipelines` and revisions with
`GET /api/pipelines/{project}/{key}`. Send `POST /api/pipelines/{project}/{key}/run`
with `X-Nebula-Action: schedule`, a JSON body such as `{"input":{"arch":"arm64"}}`
and a bearer token when authentication is enabled. HTTP `202` returns
`{"id":"…","status":"accepted"}`.
