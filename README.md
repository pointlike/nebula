# Nebula

Nebula is a local-first pipeline engine for build jobs and workflows. Write the
control flow in TypeScript or JavaScript. Go runs it in an embedded Sobek VM
and dispatches named steps. Only the steps have access to host I/O.

**Status: early implementation.** Run builds on the host or in
[pinned containers](#pin-a-toolchain),
[publish and launch pipelines from a browser](#manage-pipelines-from-the-dashboard),
[debug against recorded results](#debug-without-running-steps),
[add a step in another language](#add-a-process-handler),
[supply worker-local credentials](#use-secrets-and-resources),
[split a workflow into child runs](#when-to-use-child-runs),
resume workflows across restarts, schedule work across agents,
[fail over between coordinators](#run-a-high-availability-coordinator),
[compare run performance](#inspect-performance-and-telemetry),
[simulate capacity and failures](#simulate-capacity-and-failures) and
[manage local storage](#manage-storage). See the
[architecture](ARCHITECTURE.md) for the execution model.

During early development, each build supports one SDK and one storage format.
Use the same build to resume a run. After a breaking change, start with a
fresh database and republish projects from source. There are no migrations
between development builds. [Build and verify a local release](RELEASE.md)
to get a standalone CLI and a matching npm tarball.

## Run a pipeline

With `nebula` on your PATH, create a working project and run it immediately:

```sh
nebula init my-project
cd my-project
nebula describe
nebula check
nebula dev build.ts --fixtures fixtures.json --once
nebula run build.ts
```

`init` also accepts `--template build` for a small native build or
`--template automation` for a scheduled pipeline. Follow the generated
README for the local grants and tests. The binary includes the runtime
SDK; installing npm dependencies is optional for these runs.

### Build from source

From the repository root with Go 1.26+, Node.js 22.18+ and npm:

```sh
npm run build:cli
./nebula run --file README.md --input '{"label":"Nebula"}' examples/manifest.ts
go test ./...
```

`build:cli` installs the locked dashboard dependencies on first use, builds
the dashboard, then compiles `./nebula` with the assets embedded. The binary
runs without Node.js. Pass Go build flags after `--`, for example
`npm run build:cli -- -o /tmp/nebula`.

The `go run`, `go build` and `go test` examples below assume the dashboard
has been built. On a fresh checkout or after changing the frontend, run
`npm run build:dashboard` before using those Go commands directly.

Run `npm run bench` for the local performance suite, or
`npm run bench -- --compare main` to compare uncommitted changes with a
trusted revision. See [benchmarks](benchmarks/README.md) for workload sizes,
resource requirements and regression checks.

With the [qualification images](benchmarks/qualification/README.md) cached
in a local Docker Engine, run `npm run qualify` for a disposable smoke
test of the CLI, failover, recovery, access controls and dashboard traffic.
Longer release checks require an explicit profile.

The [manifest pipeline](examples/manifest.ts) reads the granted file once, computes
its digest and line count in parallel, then decides whether to log a summary.
The CLI writes the JSON result to stdout and logs to stderr. For a long
standalone build, add `--progress` to `run` or `resume` for step names,
attempt numbers, timings, cache hits and [reported progress](#report-work-units)
on stderr. For scripts, [add `--json`](#read-an-execution-outcome) to
distinguish a result from a suspended run.

```ts
import { all, pipeline } from "@nebula/sdk"
import { lineCount, readText, sha256 } from "@nebula/sdk/steps"

export default pipeline("inspect", () => {
  const text = readText()
  return all({ digest: sha256(text), lines: lineCount(text) })
})
```

Calling a step or pipeline creates a lazy `Task<T>`. Pass it as an argument
to declare a dependency, or `await` it to get the result. Consumers of the
same handle share one invocation. A step names a built-in handler or an
[operator-granted extension](#add-a-process-handler).

The CLI provides `sha256`, `lineCount` and `log`. `--file` adds `readText`
for one host-selected UTF-8 file up to 1 MiB. Without that flag the example
fails with `step "readText" is not registered for this run`. The VM has no
Node APIs, `fetch`, `setTimeout`, `Date` or `Math.random`. Use trusted pipelines:
the VM runs in the CLI process.

For larger examples, [run the shop workflows](examples/workflows/README.md):
test affected packages in child runs, review an offline npm release by
signal, aggregate partitions, or route incident events to a waiting run.
The [Linux build](examples/linux/README.md) compiles two real x86-64 kernels
in one workspace. [Nebula's own build](examples/self.ts) runs the Go and
TypeScript suites before packaging the CLI and SDK.

### Try the distributed playground

On Linux with Go 1.26+, Node.js 22.18+, npm and GNU coreutils, run:

```sh
./examples/playground/start.sh
```

Open [the dashboard](http://127.0.0.1:7331) and sign in as `admin` with
the printed password. Eight agents run 16 pipelines across four projects.
Watch **Queues → media**: a three-minute command arrives every two minutes.
Run `./examples/playground/scale.sh media 2` in a second terminal to
clear the backlog. For an 18-second version, start with `--profile quick`.

To follow one run at a time, start with `--quiet` or switch a running
Playground with `./examples/playground/scenario.sh quiet`. In **Pipelines**,
choose **Run** on `storefront/checks`. To turn automatic runs back on,
use `./examples/playground/scenario.sh resume`.

Ctrl+C stops the fleet. `./examples/playground/reset.sh` deletes its private
state. The [guided tour](examples/playground/README.md) covers approvals,
worker loss, reports, permissions and simulations using your run history.

### Debug without running steps

Start with a scenario or answer each request at the prompt. No registration,
Node installation or worker is needed.

```sh
nebula describe examples/release.ts
nebula dev examples/release.ts --fixtures examples/workflows/release.json
```

The [release scenario](examples/workflows/release.json) simulates approval
and publication. Type `signal 6 "reject"` to try rejection, `reset` to restore
the scenario, or `fail 7 disk unavailable` to exercise the publish error path.
Use the invocation numbers shown for your version of the file. `dev` watches
the entry, imports and fixture for changes. Saving an edit starts a fresh
pass and clears interactive overrides. Only the local orchestration
runs: `sha256` and `lineCount` compute in memory and `log` discards messages.
File reads requested by steps, commands, workspaces, extensions and child
runs require replies. No grants, credentials or artifact store are needed.

| At the prompt | Effect |
| --- | --- |
| `mock 2 "one\ntwo"` | Return JSON for a step or child, e.g. `readText` in `examples/manifest.ts`. |
| `fail 2 busy` | Fail one attempt. A retry can take another reply. |
| `signal 3 "sam"` | Deliver a local signal to the specified wait. |
| `advance 1m` | Advance sleeps, retry backoff and signal deadlines. |
| `input {"channel":"canary"}` | Restart with a new input and clear overrides. |
| `reset`, `reload`, `quit` | Restore the scenario, recompile from disk, or exit. |

For a timer example, run `nebula dev examples/events.ts`. Type `advance 1m`,
`advance 5s`, then `signal 6 "sam"`. The second page gets an answer at
65 seconds without waiting in real time.

Use `--once` for a single pass or `--json` for a machine-readable pass.
Both skip sleeps and retry delays, honor explicit signal timeouts, and
exit nonzero on errors or missing replies. Each pass has a five-second
wall-clock budget (`--timeout`) and a limit of 100,000 invocations.
If a recording or fixture fails to load, `dev --json` writes a report
with `status: "failed"`, `calls: []` and an `error` message.
A pass tests orchestration decisions; use `nebula simulate` to study fleet
capacity, placement and queueing.

#### Debug a recorded run

```sh
# Record a real run once, then edit manifest.ts.
nebula run examples/manifest.ts --file README.md --db runs.db --id manifest-1
nebula dev examples/manifest.ts --from manifest-1 --db runs.db
nebula dev --from manifest-1 --db runs.db --export-fixtures case.json
```

`--from` reads one local SQLite snapshot at startup (`--db` defaults to
`runs.db`). It reuses matching deliveries, including failures, in their
recorded order. Compare the output, or look for the first changed invocation,
its source location and the reason. A changed input, new dependency,
different request or ambiguous delivery boundary ends reuse **for the
rest of that pass**, including outstanding siblings. Supply fixtures for the
remaining work. Child results are replayed at the parent boundary. Signals
sent in `dev` never wake a real run. For durable recovery use `nebula resume`
with the original code and grants.

Run this only with trusted local code and access to the private history.
The edited pipeline receives recorded values. By default replay hides the
returned JSON and original error text. Pass `--show-values` to see them
and small call inputs and results (up to 16 KiB each). If the original
input is unavailable, supply the original JSON bytes with `--input`.
An explicitly different input starts with fixtures. `--input` takes
precedence over fixture `input`, then the verified recording or defaults.

#### Share a test scenario

```json
{
  "steps": {
    "db.migrate": [{ "error": "busy" }, { "output": 23 }],
    "notify": { "output": null }
  },
  "signals": { "review": { "timeout": true } },
  "children": { "checks": { "missing": true } }
}
```

Use `--fixtures FILE` (up to 8 MiB). Each reply has one field: `output`,
`error` with a nonempty message, `missing: true`, or `timeout: true` for a
signal. A single reply repeats. An array supplies a finite sequence in
dispatch order, including retries. Steps match by display name before
handler. An explicit `missing` or exhausted sequence pauses even if a
handler-level reply or built-in is available. Signals and children match
by name. With `--from`, the sequence starts
where the recording stops.

`--export-fixtures` creates a new file without overwriting an existing
one. It keeps public names in dispatch order within each sequence, uses
generic failures, preserves successful `null` replies and signal timeouts,
and marks other replies missing. It omits inputs, keys, logs and private
payloads. Replace the placeholders with synthetic data; add retry attempts
as needed. Use [fixtureMocks](sdk/README.md#reuse-a-regression-fixture-from-nebula-dev)
to reuse step replies in Node. See the [Linux example](examples/linux/README.md)
for two snapshots and a mutable workspace.

### Check a pipeline or project

```sh
nebula check examples/manifest.ts --file README.md
nebula check examples/catalog/release.ts --input '{"rollout":25}'
nebula check examples/automation --trigger publish \
  --event '{"body":{"action":"publish","revision":"v1.2.3"}}'
nebula check --json examples/automation
nebula check --format plain examples/release.ts
nebula check --format github examples/ci.ts
```

Use `nebula describe [FILE|DIR] [--json]` to find local pipelines, input
types, bounds, defaults and example arguments. Use `--module-root DIR`
for a single pipeline that imports above its directory. For editing,
`check --format plain` prints clickable paths; `--format github` emits
escaped GitHub Actions annotations. Diagnostics flag tasks accidentally
used as values, unjoined maps, invalid bindings and missing host or
container grants.

With no path, `check` loads `nebula.ts` or `nebula.json` in the current
directory. It checks the static import graph, declarations, declared
inputs, schedules, source policies and completion cycles. For `--trigger`,
supply the **normalized** event the mapping expects. A filtered event or a
target pinned to a different catalog revision cannot validate a mapping
against the local schema. `check` evaluates declarations and the requested
mapping in the restricted VM, without executing pipeline bodies or steps.

The checker flags uses of unavailable globals and warns about discarded
lazy tasks and missing local grants it can identify. `check` reads supplied
extension bundles and `--bindings` configuration and checks command
availability. It never resolves credentials, opens the `--file` input,
creates an artifact store or runs a step. Warnings are advisory;
errors cause a nonzero exit. `--json` writes an array of diagnostics to
stdout (`[]` when clean). Paths are relative to the module root. Lines and
UTF-16 columns start at one; zero means no position was available. For example:

```text
build.ts:5:3  warning NB1001: Discarded lazy Task will never run
  5 │   log("ready")
    │   ^
  Use await, return it, or pass it to a step, pipeline, child(), all(), or settled().
```

After flag parsing, failures loading extensions or bindings use the same
reporter (`NB2001`). Missing grants (`NB2002`) can be traced through
static imports and named re-exports in local files and captured packages.
`NB1010` warns about passing a known unary step directly to `map`,
`mapSettled` or a known array's `.map()`. Wrappers, dynamic references
and unknown callback arities can escape these checks. Use `npm run check` for
full TypeScript type checking. If a pipeline throws at runtime, `nebula run`
maps available stack frames back to the original `.ts` or `.js` files.

## Manage pipelines from the dashboard

After [building the dashboard](#build-from-source), start a coordinator
with the [example project](examples/catalog/nebula.json):

```sh
go run ./cmd/nebula serve --project examples/catalog --db catalog.db
```

Open [127.0.0.1:7331](http://127.0.0.1:7331), choose **Pipelines** and
click **Run** next to `catalog/release`. Try changing `arch` to `arm64`.
The form submits to the same scheduler as the CLI and opens the live run.
This example computes a tag and logs a plan; it needs no filesystem or
process grants.

The coordinator opens on **Overview**. Choose a project or click a phase
count to filter recent runs. **View all** opens **Runs** with the same
project and status filters.
**Needs attention** links to recent pipeline failures, interruptions,
pending signals and worker contention, even for runs outside the current
page. Administrators can also see slot usage across the whole fleet.

**Run activity** counts top-level catalog runs by completion time over
the last 6 hours, 24 hours or 7 days. Canceled runs count toward the
total but not the pass rate. Press `/` or `Ctrl+K` (`⌘K` on Mac) to jump
to a project, page, pipeline, queue or recent run. Type `run catalog/release`
to open the launch form. Choose **Search all runs** for older matches.
Search for **Permission matrix** or
**Cleanup simulator** to open those views directly.

**Pipelines** lists definitions across projects. Choose a project to narrow
the list, filter by state or latest run status, or sort by name, activity
or duration. Each strip shows up to 12 launches, newest on the right.
Open a pipeline for its **Overview**. The duration chart shows up to
32 completed launches in start order. Use the arrow keys to inspect a
bar and press `Enter` to open its run. Select a revision in the run list
to see launches of that revision, or search **Runs** by ID, revision or
trigger. Success rate and median duration use all retained passes and
failures. Child runs are available through
their parent's **Lineage** and the workspace **Runs** page.

**Runs** lists the newest starts first. Choose **Active**, **Failed** or
**Waiting** for a quick check, or use **Filters** to narrow the history by
pipeline, trigger, time range or revision prefix. Searches include older
pages. Open a row for the full run. If new runs arrive while you're reading
farther down the list, use the new runs button to return to the latest ones.

**Revisions** shows the current digest and publication history. With source
access you can compare an older revision with the current one. Administrators
can also make a revision current or run it once. Opening a launch form pins
the revision so a new publication won't silently change the code you run.

**Queued** means the run is waiting to start its first step. **Running**
means work is underway, even if other steps are queued. If a run has
already done work and needs a worker again, it shows **Waiting** with
the reason. A pipeline waiting for a signal, timer, retry or child also
shows **Waiting**. Open the run for details, or use `nebula explain RUN`.

Click the status beside the run ID to open **Run** properties. Timing
separates elapsed time from time in the worker queue and time executing
steps. Parallel steps count once: if two steps run for ten seconds while
a third queues, that's ten seconds of execution.
Approval waits and retry delays add to elapsed time only.

For a named local run, `nebula inspect --db runs.db --id RUN` includes
`queueUs` and `executionUs` in microseconds. The coordinator's
`nebula explain RUN --json` also reports the current phase and step
counts. Use `phase` when present and fall back to `status` for display.

The top **Overview**, **Pipelines** and **Runs** links cover the whole
workspace. Expand a project to see those pages for that project. If you
have more than four projects, use **All projects** to search the catalog.
**Automation** covers triggers and sources. **Infrastructure** covers
agents, worker pools, queues and storage. Pages follow your permissions.

Open the **Nebula** menu for workspace settings, or your profile menu
for account settings. **Back to workspace** returns to the page you left.
**Appearance** controls the theme and list density in this browser.
When runs are available, you can preview the spacing on your five most
recent runs and open a run directly from the preview.
Press `Ctrl+B` (`⌘B` on Mac) to switch between the full sidebar and icons.
In the compact sidebar, click a project's initials or a group icon to open
its links. Press `?` for shortcuts.

### Register a local project

`--project DIR` reads `DIR/nebula.json` or [a TypeScript project](#automation-as-code).
Repeat the flag for multiple projects.
It enables the coordinator on loopback unless you specify `--listen`. A project
lists its entry points explicitly:

```json
{
  "name": "catalog",
  "pipelines": { "release": "release.ts" }
}
```

Use letters or digits followed by letters, digits, `.`, `_` or `-` for names
and keys (100 characters maximum). Paths and relative imports stay inside the
project; symlinks are rejected. Nebula watches the manifest and imported
files, reports errors in the dashboard and keeps the last good revision.
An edit publishes definitions; runs require a launch or a matching trigger.
Removing an entry stops watching it; use **Settings**
to disable or archive its published pipeline.

### Define the run form

The optional `inputs` declaration infers the TypeScript parameter, validates
values and generates the browser form. For example:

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
out-of-range numbers and explicit `null` are rejected. Default values apply
before the concurrency group and pipeline body, including in `simulate()`.
See the [typed tests](sdk/inputs.test.ts). Pipelines without a schema still
accept arbitrary JSON through the editor and default to `null`.

Use `input.object` and `input.array` to describe a JSON structure directly.
For example, add these fields inside `inputs`:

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
Give an object `default: {}` to apply its field defaults when the entire
object is omitted. Labels, placeholders, descriptions and validated examples
guide the launch and automation forms; only `default` supplies a value.

- Use `input.number` for finite numbers and `input.integer` for safe integers
  (−9,007,199,254,740,991 to 9,007,199,254,740,991). Bounds are inclusive.
- String lengths count Unicode code points. A `pattern` is a string; use
  `^` and `$` to match the entire value. The portable subset supports
  literals, character classes, `.`, `\d`, `\w` and simple repetitions.
  Anchor variable repeats and separate them with a literal outside the
  preceding class, as in `"^[a-z]+-[0-9]+$"`. Groups, alternatives,
  backreferences and lookarounds are rejected at definition time.

### Set execution limits in TypeScript

The [target checks example](examples/check-targets.ts) combines a generated
form with `jobs: 2`, `timeout: "1m"` and `queueTimeout: "15s"`:

```sh
nebula describe examples/check-targets.ts
nebula run --allow-exec --artifacts ./objects examples/check-targets.ts
```

| Option | What it limits |
| --- | --- |
| Pipeline `jobs` | Simultaneous physical steps (1–1,000,000). Waiting for a timer, signal or retry delay uses no slot. |
| Pipeline `timeout` | One execution turn, including queue time. Durable suspension releases the budget; a wake starts a fresh turn. |
| Pipeline `queueTimeout` | Wait for the run's concurrency group, and the default queue limit for each step attempt. |
| Step or `exec` `queueTimeout` | Time from ready to authorization, overriding the pipeline's queue limit. An expired request fails without starting. |
| Step or `exec` `timeout` | Execution budget starting at authorization, separate from queue time. Each retry gets fresh queue and execution budgets. |

Use positive durations such as `250`, `"1.5s"` or `"10m"` (whole
milliseconds, at most 36,500 days). Explicit `--jobs` and `--timeout` or
authorized launch overrides take precedence over definition defaults.
Coordinator time limits, worker capacity and concurrency permits still apply.
Inline pipeline calls share the owning run's limits; a separate `child()`
can narrow the inherited job and time limits. Catch a step timeout with
`try`/`catch` or `settled`; expiry of the entire turn stops the run.

### Publish and launch from the CLI

A coordinator started with `serve --listen 127.0.0.1:7331 --db catalog.db`
can store definitions without a watched directory. From a second terminal:

```sh
go run ./cmd/nebula publish examples/catalog
go run ./cmd/nebula publish --project tools --name checks examples/scheduling.ts
go run ./cmd/nebula pipelines
go run ./cmd/nebula launch --input '{"arch":"arm64","rollout":25}' catalog/release
```

Use `--server URL` or `NEBULA_SERVER` for a different coordinator. `publish`
defaults to the current directory. For a single file, `--module-root` can
widen its import root. `launch` returns the accepted run ID; use `--revision`
with a full digest from **Revisions** to select older code. The coordinator
stores the orchestration source closure, not the application checkout. A
pipeline revision pins the workflow code; `snapshot()` still reads the
coordinator's `--source` grant. Pass an immutable source reference when the
build must use exactly the same application inputs.

### Operate a pipeline

- Open a pipeline's **Overview** for recent activity or **Runs** for its
  full history.
- **Insights** shows execution trends, resource use and comparisons for administrators.
- **Simulations** lets administrators compare capacity changes and model failures.
- **Revisions** compares changed source files, runs a particular revision or
  makes it current. Publishing again moves the current pointer and retains
  operator settings. A watched directory also publishes on service startup.
- On a finished run, open **Rerun** for **Rerun all**, **Rerun failed** or
  **Rerun selected**. The [impact preview](#rerun-a-pipeline) shows what can
  be reused. **Run with changes** edits a copy; **Run latest** revalidates
  the recorded inputs against the current revision.
- **Resume** continues the original run. It checks the retained coordinator
  submission, history version, grants and outstanding authorizations.
  Waiting runs wake automatically.
- **Settings** overrides the queue and priority declared in code. An explicit
  administrator launch override takes precedence. Disabling or archiving a
  pipeline blocks new launches and leaves existing runs intact.
- Grant access to named users, teams or service accounts as described below.
  Administrator-only launch overrides include replaying saved parameters,
  which are retained privately in the journal even without previews.

The HTTP equivalents are `GET /api/pipelines`, `GET /api/pipelines/{project}/{key}`
and `POST /api/pipelines/{project}/{key}/run`. Send `X-Nebula-Action: schedule`
on writes, a JSON object such as `{"input":{"arch":"arm64"}}`, and a bearer
token when authentication is enabled. A successful launch returns HTTP 202.
For unregistered one-offs, `nebula run pipeline.ts` still needs no service.

## Manage a coordinator

Pipeline authors choose what to run in `nebula.ts`. Administrators decide
what capacity is available and who may use it. Use the dashboard for a
manual change, or review the same resources as [TypeScript](examples/admin/nebula.admin.ts)
or JavaScript. `nebula publish` never applies administrative configuration.

Try this with the [local catalog](#manage-pipelines-from-the-dashboard)
running in a separate terminal:

```sh
nebula admin check examples/admin/nebula.admin.ts
nebula admin describe examples/admin/nebula.admin.ts
nebula admin plan examples/admin/nebula.admin.ts --out plan.json
nebula admin apply plan.json
nebula config explain catalog/release
nebula launch catalog/release
```

The example creates two queues, registers a pool and sets a default queue
and limits for the `catalog` project. A queue controls **when** eligible work
starts. A pool limits **where** it can run. Neither grants execution rights.

### Write a declaration

Use plain object maps or the SDK's typed `queue()` and `pool()` references.
The same module works with a `.js` extension:

```js
import { defineAdmin } from "@nebula/sdk/admin"

const teams = ["storefront", "analytics"]
export default defineAdmin({
  queues: Object.fromEntries(teams.map(team => [
    `${team}-ci`, { weight: 3, maxConcurrentRuns: 6 },
  ])),
  projects: Object.fromEntries(teams.map(team => [
    team, { defaultQueue: `${team}-ci`, limits: { maxParallelism: 8 } },
  ])),
})
```

The CLI evaluates the entry and its relative imports locally with the
embedded compiler and restricted VM. No Node installation is needed.
Use functions, loops and explicit environment-specific entry files. Keep
credentials out of declarations: the result is plain data, visible to
administrators in plans and history. `check` (also called `validate`) validates
the local definition; `plan` also checks the coordinator's current resources
and permissions. Pass a JavaScript entry explicitly, for example
`nebula admin plan nebula.admin.js`. The default entry is `nebula.admin.ts`.

| Resource | What it controls |
| --- | --- |
| `queues` | Relative scheduling `weight`, `maxConcurrentRuns` (zero means unlimited), description and archival. |
| `pools` | Pool description, registration limit (`maxAgents`) and archival. |
| `projects` | Default queue and priority, allowed queues and pools, `limits.maxParallelism` and `limits.maxTimeout`. |
| `settings` | Run and ready-step capacity, critical preemption, execution defaults and limits, audit and delivery retention, event backlog limits. |
| `retention` | [Cleanup rules](#set-a-retention-policy) for runs, logs, previews, revisions and unused artifacts. |
| `grants` | Existing users, teams or service accounts and their roles, for example `{ subject: "team:engineering", role: "runner", scope: "catalog" }`. |

### Review and apply

`nebula admin plan` shows the difference without applying it. `apply` can
take a declaration directly or a saved plan. A saved plan contains resolved
data: changing a source file after review does not change the apply. Plans
are bound to the installation and configuration version. If either changes,
generate and review a new plan. Reapplying the same declaration produces
no further changes. `nebula admin status --json` includes current owners.

With [simulation history](#simulate-capacity-and-failures) recorded, use
`nebula admin plan nebula.admin.ts --simulate --since 7d` to compare the
recorded workload with the proposed queue weights, concurrency, ready-step
limit and critical preemption. This models scheduling of recorded arrivals;
it cannot predict changes to admissions, defaults, archiving or pool membership.

For manual resources, use **Infrastructure → Queues**, **Worker pools** or
**Administration → Settings**. Export a starting point for code review with
`nebula admin export --format ts > nebula.admin.ts`. Use `--adopt` when
planning an intentional transfer from manual to declarative management.
Choose a stable `--owner` for each independently deployed declaration.
Other owners and manual editors cannot overwrite managed resources.
Operational actions such as pausing a queue are independent of ownership.

Treat each named resource as a complete definition. In `settings`, omitted
required capacities, retention day counts and the preemption switch keep
their current values; omitted optional defaults and ceilings are cleared.
Omitting a whole resource leaves it alone. To remove a project policy or
grant, drop it from the declaration and explicitly include its key:

```sh
nebula admin plan nebula.admin.ts --remove projects/shop \
  --remove 'grants/team:engineering runner shop' --out removal.json
nebula admin apply removal.json
nebula admin history --key projects/shop
```

Queue and pool names are permanent. Archive a resource with `archived: true`
and restore it with `archived: false`. First remove policy references, move
active pipelines off the queue and move or revoke pool registrations.
The `default` queue always exists. For a manually managed resource:

```sh
nebula queue create nightly --weight 2 --max-concurrent-runs 4
nebula queue update nightly --weight 1
nebula queue get nightly
nebula admin history queues/nightly
nebula queue archive nightly
nebula queue unarchive nightly
```

### Inspect launch settings

For each applicable field the first supplied value wins: run override,
pipeline settings, pipeline definition, project default, system default,
then the built-in fallback. System and project ceilings can lower parallelism
and timeout. The coordinator's `--timeout` remains a hard limit. Nonempty
project allowlists restrict the chosen queue and eligible worker pools.
An excluded queue blocks the launch; a pool restriction intersects with
execution grants and step requirements.

```sh
nebula config explain catalog/release --jobs 12 --timeout 5m
nebula config explain --run RUN_ID --json
```

Queue weight changes affect future scheduling decisions. Reducing the run
limit lets existing reservations drain. A changed launch default affects new
runs. Administrators can preview the requested and effective values, sources
and limits in the pipeline settings or launch form. Run details show what
was recorded at admission, even after a restart. Older runs without a record
show that history is unavailable. Use **Queues** or `nebula explain RUN_ID`
for current placement. Live permissions are checked before new work starts.

On the first coordinator startup (`serve --listen` or `serve --project`),
`--config` seeds scheduling and retention settings. Subsequent restarts
and PostgreSQL leadership changes restore the persisted configuration,
enrollments and holds before recovery. Startup logs identify the mode,
whether the revision was seeded or restored, and the retention source.
Keep database and TLS configuration, identity providers, static agent
credentials and host execution grants in deployment configuration.

The [coordinator](deploy/config.json) and [S3](deploy/s3.json) JSON files
accept `"schemaVersion": 1`. Omitting it selects v1. This file version is
independent of the saved configuration revision. Use one UTF-8 object with
exact, case-sensitive field names. Duplicate keys, unknown fields and
`null` are errors.

In deployment files and administrative settings, `maxRuns`, `maxReady`,
`maxPendingEvents`, `maxPendingBytes`, `auditRetentionDays` and
`deliveryRetentionDays` must be positive when present. Omit them to use
bootstrap defaults or preserve the current limits in an administrative
plan. A queue's `maxConcurrentRuns: 0` still means unlimited, and
`preemptForCritical: false` explicitly disables preemption.

## Users, teams and execution access

Standalone `nebula run` and `nebula ui` need no account. A fresh loopback
coordinator without `NEBULA_TOKEN` starts in **Trusted local mode**. Anyone
who can reach it has administrator access. Choose **Keep local** to dismiss
the prompt, or set up accounts when you're ready.

### Enable sign-in

1. Choose **Enable sign-in** on **Overview**, in the sidebar profile menu
   or under **Administration → Settings**.
2. Choose a username and password for the first administrator. Review the
   changes, confirm and select **Create admin and enable sign-in**.
3. Sign in to the CLI with `nebula login http://127.0.0.1:7331 --user NAME`
   and the password on stdin. Give scripts their own tokens. Triggers
   without a service account now need an explicit machine grant, such as
   `nebula grant system:automation use pool:general`.

The wizard signs you in immediately. This database keeps requiring sign-in
after a restart, even on loopback without a token. Keep at least one enabled
user with a local password and the `admin` role, directly or through a team.

If you start with a private `NEBULA_TOKEN`, the first visit opens setup
and requires that token to create the administrator. Setup closes as soon
as any user or service account exists. Keep the token for subsequent starts
and CLI administration. Remote coordinators also require `--tls-cert` and
`--tls-key`. OpenID Connect requires `NEBULA_TOKEN` even on loopback.

**Recovery:** Start the coordinator against the same database with a private
`NEBULA_TOKEN`. Set that value in the administration terminal, point
`NEBULA_SERVER` at the coordinator and run
`nebula user password NAME < new-password-file`. Unset the token in the
terminal before testing the new login.

### Manage your account

Click your name at the bottom of the sidebar. **My profile** shows your
teams, effective grants and pipeline access. **Sessions** lets you revoke
one browser at a time. **API tokens** lists personal tokens and CLI logins.
Copy a new token before selecting **Done**; its secret appears only once.
**Change password** requires the current local password and signs you out
everywhere, revoking all your tokens too. **Sign out** ends just this
browser session.

### Administer accounts

In **Administration → Users**, choose **Create user**. Select a local
password or supply the exact OpenID Connect issuer and subject. An optional
initial role and scope are saved with the account. Open a user to see
direct and inherited grants, manage teams and credentials, reset a password
or disable access. **Service accounts** use tokens instead of passwords.
Their inspector lists pipelines pinned to that identity. Disabling it
blocks new launches of those pipelines. Under **Teams**, preview which
grants a member would lose before confirming removal. The preview
compares known scopes with the account's remaining grants.

Use **Permissions → Permission matrix** to compare users, teams and service
accounts at a selected scope. Select a cell to trace its direct and team
grants. A grant describes a capability; **Access explorer** checks a
specific launch against the current policy and revision. Use **Grants**
to review and confirm changes. For example,
give a team `runner` on a project and `use` on an eligible pool to let
members launch its pipelines. The equivalent CLI workflow is:

```sh
# Administration terminal, NEBULA_TOKEN set. Read passwords from stdin.
nebula user create alice < alice-password
nebula team create engineering
nebula team add engineering alice
nebula grant team:engineering runner backend
nebula grant team:engineering logs backend/tests
nebula grant team:engineering use pool:general

# Give a named account dashboard administration rights.
nebula user create operator < operator-password
nebula grant user:operator admin '*'

# Alice's terminal, no NEBULA_TOKEN
nebula login https://ci.example.org --user alice < alice-password
nebula whoami
nebula launch backend/tests
nebula logout
```

Search **Administration → Audit log** for account and permission changes.
Combine actor, action, target, result and local time filters. Select an
event for its recorded details and links to related identities and scopes.
`nebula access list` and `nebula audit --q alice` expose access and audit
records on the CLI. The audit log has its own `auditRetentionDays` setting
(default 90, range 1–3650).

**Catalog grants** are additive through team membership and inherited from
`'*'` to project to `project/pipeline`. New accounts have no grants by default.

| Role | Grants |
|---|---|
| `viewer` | Catalog metadata and run history |
| `runner` | Viewer plus launch the current revision with validated inputs |
| `operator` | Runner plus cancel and resume |
| `maintainer` | Operator plus edit operational defaults and lifecycle |
| `admin` | Instance administration; only at `'*'` |

`logs`, `previews`, `artifacts`, `signal` and `publish` are separate grants
that also imply viewing the target. `publish` allows source access and publishing
definitions. Changing event routing, publishing or changing settings on a
service-bound pipeline, promoting revisions, raw `run --remote` submissions
and instance-wide diagnostics require an administrator. A job's logs, outputs
and source may contain sensitive data. Grant these capabilities deliberately.
`nebula revoke team:engineering runner backend` removes that grant; other
memberships may still provide access.

The optional shared `NEBULA_RUN_TOKEN` maps to `system:runner`: catalog-wide
view, logs and previews, use of `general`, and current-revision launches only
where **Settings** enables shared runners. Keep it distinct from the admin
and agent tokens. Named accounts use explicit grants instead of this switch.

### Limit execution to particular machines

`view`, `use` and `manage` apply to `pool:NAME` or `agent:ID`. Both `use`
and `manage` imply view; managing a worker permits drain/undrain without
granting execution. A pool grant covers **all** its machines. Grant individual
agents instead for a subset. Give restricted workers a [named enrollment](#add-an-agent)
or an individual `agents` entry. The embedded agent is `agent:local`.

```sh
nebula grant team:engineering use agent:large-01
nebula grant team:platform manage pool:build
nebula access set backend --pools general,build
nebula access set backend/tests --agents local,large-01
nebula access check alice backend/tests
```

For [secrets and resources](#use-secrets-and-resources), also grant the
execution identity `use` on the exact name, for example
`nebula grant service:deployer use resource:releases`. A resource grant
allows the consumer to read its nested credentials. A direct request for
one of them needs its own grant, e.g. `use secret:signing-key`. Revocation
blocks new authorizations, including retries, without canceling a running
command.

`access set` replaces the entire boundary for its scope; omitted lists are
unrestricted. `access clear backend/tests` removes that boundary. Project and
pipeline restrictions intersect, including for admins. They can narrow the
execution identity's rights, never expand them. A step's `requires.pool`,
labels, resources and environment further narrow placement. Queues and
labels confer no privileges. An explicitly forbidden pool fails immediately;
an eligible but busy or offline worker waits within the queue and run timeouts.
Administrators can open **Administration → Permissions → Access explorer**
or choose **Check access** on a pipeline to select it in the explorer.
Choose an account to see its teams, actions, execution identity and
permitted machines for the current revision. The equivalent CLI command
is `nebula access check ACCOUNT PROJECT/PIPELINE`.
Expand **Why this result?** to inspect the revision pin, project and pipeline
boundaries, pools and execution grants.
`nebula explain RUN` returns JSON with reasons, codes and next steps for
up to 100 invocations of a visible run. For example, check a failed data
dependency before its blocked consumer. `--json` emits compact output.
Administrators get more detail on placement mismatches. Use
`nebula cluster RUN` for the scheduler snapshot.

To let someone start a deployment without shell access to production, bind
one **reviewed immutable revision** to a service account:

```sh
nebula service-account create deployer
nebula grant service:deployer use pool:production
nebula access set releases/deploy --pools production \
  --run-as service:deployer --revision "$REVISION"
nebula grant team:release runner releases/deploy
```

Use the 64-character digest from `nebula publish`. Publishing different
code cannot inherit the binding: launches of the new revision are refused
until an administrator replaces the binding. Treat inputs and signals as
untrusted in delegated code. Never allow them to select arbitrary commands,
scripts or executable artifacts. A trigger uses the same pinned identity;
without one, managed triggers use `system:automation`, which needs an explicit
grant such as `nebula grant system:automation use pool:general`. Such a grant
applies across unbound automated pipelines, so only allow trusted publishers.

Each run records who initiated it, its origin and who executes it. Removing
launch or machine rights, disabling the account, or replacing its delegation
blocks new authorizations, including after a wait, retry or restart. Already
authorized work can finish; use cancel to stop a run. A mutable workspace
never moves to work around revocation. Revoking a login token ends that
credential's access; it does not disable its owner's submitted jobs.

The **Artifacts** tab lists committed output trees even when previews are off.
With the `artifacts` capability, `GET /api/run-artifact?id=RUN` lists up to
100 trees. Pass the last digest as `after` for the next page, or use
`digest=sha256:…` to download a listed tar file. Knowing a digest or
supplying it as a pipeline input does not make it a downloadable output.

### Tokens and single sign-on

```sh
nebula service-account create ci
nebula token issue service:ci --label build-bot --ttl 720h
nebula token list
nebula token revoke TOKEN_ID
nebula login https://ci.example.org < token-file
```

The issue response contains `secret` once. Use that value alone in the file
or as `NEBULA_TOKEN`. Browser and password CLI logins last 12 hours. Personal
and service tokens expire after at most 365 days. Password reset and disable
revoke all outstanding credentials. CLI credentials are stored per server
in a private `nebula/credentials.json` under the user config directory
(`NEBULA_CONFIG_DIR` overrides the directory). `NEBULA_SERVER` overrides the
most recent server; `NEBULA_TOKEN` overrides saved credentials. Logout revokes
a password login and forgets a supplied personal token locally.

Optional OpenID Connect uses one issuer and explicitly provisioned subjects.
Add this to the coordinator `--config`, set the secret environment variable
and register the exact redirect URL with the provider:

```json
{
  "oidc": {
    "issuer": "https://id.example.org",
    "clientId": "nebula",
    "secretEnv": "NEBULA_OIDC_SECRET",
    "redirectUrl": "https://ci.example.org/auth/oidc/callback"
  }
}
```

```sh
nebula user create bob --issuer https://id.example.org --subject "$SUBJECT"
```

SSO uses the verified issuer and subject, never a self-asserted email or
group name. Coordinator backups contain the account database, token hashes,
permissions and audit records. Protect them like the live database.

## Automate a pipeline

Start the coordinator with `serve --project examples/catalog --db catalog.db`.
As an administrator, open **Triggers** and create an interval for
`catalog/release`. Set it to `1m`, enter the release parameters and check the
preview. The trigger's delivery history links to the runs it creates. Pause
the trigger to stop automatic launches. Definitions, next occurrences and
deliveries survive a coordinator restart with the same database.

All triggers can follow the **current** pipeline revision or pin an explicit
revision. Each delivery resolves its target when received. A later update
cannot change pending work. Triggered runs use the pipeline's normal queue,
priority, concurrency policy and host grants. A dry run checks mapping and
validation without submitting a run. Trigger administration, testing and
delivery history are unavailable to runner credentials.

### Inspect automation

**Triggers** and **Sources** share two additional views. **Upcoming** groups
active schedules by start time in the browser's timezone. Choose today,
tomorrow or the next seven days, then use the collisions filter to see
simultaneous starts. Dense days show the first 300 distinct times. These
are planned occurrences, not guarantees of available execution capacity.

**Activity** lists deliveries, signals to existing runs and source events
with no routes. Filter by project, source, trigger or outcome, or search for
an event, delivery or run ID. Open a receipt to follow each subscription
separately. Retries with the same event ID and content count as duplicates
of that receipt. The delivery links to its run. Click the run status and follow
the delivery link under **Source** to return to the receipt.

Open **Dry run** on a saved definition to test an example or load a retained
event. Edit the JSON and choose **Run test**. A dry run evaluates the
current definition without writing a delivery, submitting a run or sending
a signal. In contrast, **Replay** on a delivery submits only that route,
using its original trigger version and pipeline revision. It does not repeat
source ingestion or other subscriptions.

### Schedules

- Cron uses five fields: minute, hour, day of month, month and day of week.
  Lists, ranges, steps, three-letter month/weekday names and Sunday `0` or `7`
  are supported. Two restricted day fields match if either matches.
  Supply an IANA timezone such as `Europe/Warsaw` or use UTC. A skipped local
  minute never fires; a repeated one fires twice at separate instants. Intervals use
  elapsed time, for example `15m` or `1d`, anchored to activation rather than
  the last run's completion. The interval must be between `1s` and `36500d`
  and resolve to a whole number of milliseconds.
- When offline, **latest** (default) submits just the latest missed occurrence.
  **All** submits the most recent bounded batch in chronological order
  (default 10, maximum 100). **Skip** only submits the most recent slot if
  it is at most one second late.
- Pausing stops new events and defers pending deliveries. Resuming schedules
  from now, without catching up the paused period. Changing a schedule's
  timing resets its anchor; changing only its inputs preserves the next slot.
  Removing a trigger cancels unsubmitted deliveries. Already submitted runs
  continue independently.

### Webhooks and Git events

Set a dedicated secret in the **coordinator** environment before starting it,
for example `RELEASE_KEY`. Enter the variable name in the trigger, never the
secret value. Copy the `/hooks/{id}` URL from its details. For a bearer
webhook using the JSON body as pipeline input:

```sh
curl "$HOOK_URL" -H "Authorization: Bearer $RELEASE_KEY" \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: release-123' \
  -d '{"revision":"v1.2.3","arch":"arm64"}'
```

For HMAC, send `X-Nebula-Signature: sha256=<hex>` computed with HMAC-SHA256
over the exact request bytes. A hook accepts up to 1 MiB of UTF-8 JSON.
HTTP 202 returns a `deliveryId` after the database commit. Reusing an
`Idempotency-Key` on the same trigger returns the original ID and increments
the duplicate count. Without a key, each generic request is a new delivery.
An unknown hook returns 404. If storage is temporarily unavailable during
lookup, `/hooks/{id}` returns 503 with `Retry-After`. Retry with the same key.

GitHub uses `X-Hub-Signature-256` and `X-GitHub-Delivery`. GitLab uses
`X-Gitlab-Token` and `Idempotency-Key` or `X-Gitlab-Event-UUID`. Push, tag and
pull/merge request events support repository and branch or tag filters;
`*` matches across `/`. Pull requests match the target branch. Deleted refs
and unrelated events are filtered. The adapters expose normalized fields and
the original body to code-defined mappings. Receiving a Git event neither
publishes definitions from that repository nor checks out application source.

### Automation as code

Use `nebula.ts` instead of `nebula.json` to publish triggers alongside
pipelines. Each pipeline must be a unique default export imported directly
from its entry file. For example, in a directory containing a copy of
[`release.ts`](examples/catalog/release.ts):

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

Run `nebula publish DIR` or watch the directory with `serve --project DIR`.
Only `nebula.ts` reconciles code-owned triggers. Remove a declaration and
republish to delete it. Pause state survives publication. Dashboard-defined
triggers are edited separately. Trigger names are unique within each project.

Try `go run ./cmd/nebula serve --project examples/automation --db automation.db`
for a [complete example](examples/automation/nebula.ts). Its scheduled
jobs need no grants. To receive hooks set the corresponding `RELEASE_KEY`,
`GH_KEY` or `GL_KEY` environment variable before starting the coordinator.
`when` and `input` callbacks must be synchronous and have no access to
handlers or the host. You can exercise them directly in a Node test:

```ts
import { previewSchedule, simulateTrigger } from "@nebula/sdk/testing"
import automation from "./examples/automation/nebula.ts"

const { publish, nightly } = automation.triggers
const result = simulateTrigger(publish, {
  body: { action: "publish", revision: "v1.2.3" },
})
// { status: "matched", input: { revision: "v1.2.3" } }
const slots = previewSchedule(nightly, { from: "2027-01-01T00:00:00Z", count: 5 })
```

`simulateTrigger` uses the locally imported pipeline's schema. To check a
trigger pinned to a different revision, use **Dry run** on the coordinator;
it validates mapped inputs and applies defaults from that revision.
`previewSchedule` returns `Date` instances strictly after `from`. The Node
preview and Go scheduler share [calendar test vectors](internal/schedule/testdata/slots.json);
their IANA timezone data versions may differ.

`onSuccess(source, target, options)` and `onCompletion(source, target, options)`
start independent runs in the same project. Completion events include
`run.id`, `project`, `pipeline`, `revision` and `status` (`passed`, `failed`
or `canceled`) under `event.run`. Cycles are rejected even through paused
triggers. To share typed outputs and a single history, compose pipelines
with `await` instead.

### Shared event sources

Use one source when several triggers should share an endpoint, a decoder
and a delivery ID. A source can also [signal an existing run](#route-a-source-to-a-wait).
Declare sources and subscriptions in `nebula.ts`. The
[sources example](examples/sources/nebula.ts) accepts release notifications
from an external producer and push events from a custom webhook provider.

```sh
export RELEASE_KEY="$(openssl rand -hex 32)" FORGE_KEY="$(openssl rand -hex 32)"
go run ./cmd/nebula serve --project examples/sources --db sources.db
```

In **Triggers → Sources**, open `releases` and copy its endpoint into
`NEBULA_SOURCE_URL`. Use the same `RELEASE_KEY` in the sending shell:

```sh
curl "$NEBULA_SOURCE_URL" -H "Authorization: Bearer $RELEASE_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"id":"release-184","type":"release.published","data":{"version":"6.17"}}'
```

Repeat the request to see the same receipt ID. The event history shows the
outcome of each subscription separately. **Dry run** tests a fixture without
creating receipts or runs. Pausing a source stops new intake; previously
accepted deliveries continue. Pause a subscription to defer its pending work
and exclude it from new events. Sources and subscriptions keep their addresses
and pause state across publication under the same names.

An external source can use an event map for compile-time types, a runtime
allowlist (`events: ["release.published"]`), or decoder functions that infer
types and validate incoming data. A TypeScript type alone does **not** check
the wire payload. For example, with the example's `build` pipeline:

```ts
import { project, source } from "@nebula/sdk/project"
import build from "./build.ts"

const releases = source({
  secretEnv: "RELEASE_KEY",
  events: {
    "release.published"(data: unknown) {
      if (!data || typeof data !== "object" || !("version" in data) ||
          typeof data.version !== "string") throw Error("Expected a version")
      return { version: data.version }
    },
  },
})

export default project({
  name: "releases",
  pipelines: { build },
  sources: { releases },
  triggers: {
    stable: releases.on("release.published", build, {
      when: release => !release.version.includes("-rc"),
      input: release => ({ revision: release.version }),
    }),
  },
})
```

The `when` and `input` callbacks receive **decoded data**. Omit `input` to
pass it through when it already matches the pipeline. Declared input objects
are closed, including nested objects. If an event carries `{ ref, id }` and
the pipeline accepts only `ref`, use `input: ({ ref }) => ({ ref })`.
An invalid mapping affects only its own delivery. A decoder error rejects
the entire event before admission.

#### Custom webhook providers

Define a reusable adapter in a relative TypeScript module. For example, this
one handles a provider that sends the commit as `after`:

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

Register `sources: { repo }` and use `repo.on("push", build, { input: e =>
({ revision: e.sha }) })`. The sender posts its original JSON to
`/v1/sources/{id}/webhook`. Go authenticates the exact bytes before running
the adapter. HMAC uses SHA-256 in hex; the default header is
`X-Nebula-Signature` and prefix is `sha256=` (use `""` for bare hex).
For standard padded Base64 use `encoding: "base64"`. Set
`timestamp: { header: "X-Time", toleranceSeconds: 300 }` inside the HMAC
policy to require a Unix-seconds header and sign `timestamp + "." + rawBody`.
The default tolerance is 300 seconds when timestamp verification is enabled.
Other authentication choices are `"bearer"` and `{ type: "token", header: "X-Secret" }`.
Use a distinct secret per source. Set `headers: ["X-Org"]` to expose selected
non-secret metadata as `headers["x-org"]`. The delivery header is required;
the event header is optional. Delivery IDs and routing headers are outside
the HMAC, so base authorization decisions on signed content. Return `null`
to acknowledge and ignore an unrelated event.

On retry, authenticate with the current source credentials and send the
same delivery ID, body, event and original selected headers. Within the
receipt retention window, Nebula compares the headers selected when it
first accepted that delivery. Republishing with a different header list
doesn't change the comparison. A changed original value still returns 409.

Test a decoder or all subscriptions in Node with no server:

```ts
import { simulateEvent, simulateSource } from "@nebula/sdk/testing"
import app from "./examples/sources/nebula.ts"

const fixture = { type: "release.published", data: { version: "6.17" } }
const decoded = simulateSource(app.sources.releases, fixture)
const routed = simulateEvent(app, "releases", fixture)
if (routed.status === "accepted") console.log(routed.triggers, routed.signals)
```

#### Producer protocol v1

Any language can `POST /v1/sources/{id}/events` with a dedicated bearer
credential. Send exactly `{id,type,data}` as UTF-8 JSON, up to 1 MiB. `id`
is a stable nonblank string of at most 256 UTF-8 bytes, scoped to the source.
`type` matches `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`. `data` is a JSON value.
Use HTTPS outside loopback. A producer cannot choose a pipeline or run policy.

| HTTP | Meaning |
| --- | --- |
| `202` | Committed. `{"receiptId":"rcpt_…","status":"accepted"}` or the original receipt with `"duplicate"`. |
| `400`, `401`, `413`, `422` | Invalid envelope, credential, size or rejected event. Correct the request. |
| `409` | The ID already identifies different content. |
| `429`, `503` | At capacity, paused or temporarily unavailable. Honor `Retry-After`. |

Acknowledge upstream **only after a receipt**. A receipt means the event
was accepted, even if no subscription matches. If the response is lost,
retry the same ID and serialized content, including field order inside
`data`. A poller advances its cursor after **all** events on the page have
receipts. Keep the retry window within `deliveryRetentionDays`.
`maxPendingEvents` (default 10,000) and `maxPendingBytes` (default 67,108,864)
in `--config` bound each source's pending event count and normalized payload
bytes. Fan-out counts once. Already accepted IDs still return receipts at
capacity or while paused.

For an external Node producer, `@nebula/sdk/connector` wraps that protocol:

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

`emit(event, { signal })` retries transient failures with the same serialized
bytes. Defaults: `maxAttempts: 3` total and `timeoutMs: 10000` per attempt.
`ConnectorError` exposes `code`, `retryable`, `status` and `retryAfterMs`
when available. Keep the connector, upstream dependencies, credentials and
progress in the producer process, outside the project VM.

Pass a fake to the same producer function in tests, then route its captured
events through the project:

```ts
import { fakeConnector } from "@nebula/sdk/connector"
import { simulateEvent } from "@nebula/sdk/testing"
import app from "./examples/sources/nebula.ts"

const fake = fakeConnector<Events>()
await publish(fake.emit, "release-184", "6.17")
const result = simulateEvent(app, "releases", fake.events[0])
// Expected: announce and stable both match.
```

See [lost-response and partial-page examples](sdk/connector.test.ts).

### Delivery history and retention

A delivery stays `pending` while capacity is full. `filtered` means no match;
`invalid` includes a diagnostic. `submitted` links to the new run, whose
execution may still fail. Manual replay creates a new delivery with the
original configuration and revision and can repeat effects. Schedules are
replayable; for other events opt in with `keepPayload: true`. By default raw
payloads are cleared once processed. Resulting pipeline inputs are still
stored privately with the run as for a manual launch.

`settings.deliveryRetentionDays` in the [coordinator configuration](#manage-a-coordinator) sets the retention
and deduplication window (default 30 days, range 1–3650). The hourly sweep
excludes pending requests. After expiry the same key can create a new run.

## Compose pipelines across files

Pipelines infer their parameters from the body. In the [C example](examples/build.ts),
both builds share one snapshot and call the same [helper](examples/compile.ts):

```ts
import { all, pipeline } from "@nebula/sdk"
import { snapshot } from "@nebula/sdk/build"
import { buildAndCheck } from "./compile.ts"

export default pipeline("build", async () => {
  const tree = snapshot()
  const [debug, release] = await all([
    buildAndCheck(tree, "debug"),
    buildAndCheck(tree, "release"),
  ])
  return { debug, release }
})
```

For a step backed by a registered handler, declare its function signature:

```ts
import { step } from "@nebula/sdk"
import type { Artifact } from "@nebula/sdk/build"

type Mode = "debug" | "release"
const compile = step<(tree: Artifact, mode: Mode) => Artifact>("compile")
```

Each argument accepts a value or a task. Nebula starts independent dependencies
together and passes their results in argument order. If a dependency fails, the
consumer is blocked. Only direct arguments resolve automatically; use `all`
to collect tasks into an array. Step signatures have a fixed number of arguments.
Use an array for a variable-length list or an options object for optional fields.
`step<Input, Output>(name)` still works for single inputs, including arrays.
Resolve handles before putting them in a JSON payload or result. For example,
return `all({ digest: sha256(text) })` to run the hash and return its value.
Serializing `{ digest: sha256(text) }` fails because `digest` is still a task.
The CLI passes one JSON value to the default export via `--input`.

**TypeScript migration:** `pipeline<I, O>` now takes one input of type `I`,
including an array or tuple. Call `pipeline<string[], number>("size", xs =>
xs.length)` with one array. For positional arguments, annotate the body
parameters or use `pipeline<(name: string, count: number) => string>`.

The CLI bundles static relative imports and re-exports with explicit `.ts` or
`.js` extensions. It supplies `@nebula/sdk`, `/steps`, `/build`, `/events`
and `/telemetry`, plus `/project` in the project configuration. The entry
file's directory is the default module root. Use `--module-root .` to share
helpers under the current directory. Relative imports cannot traverse
symlinks or `node_modules`. `--source` separately grants a directory to
`snapshot()`. Node built-ins, `require()` and dynamic imports are unavailable.

### When to use child runs

Call `compile(source, target)` to keep the work in the current run. This is the
cheapest way to reuse a workflow. Use `child(compile, source, target)` when each
target needs its own history, logs, scheduling policy or recovery boundary.
Both calls are lazy and return the same `Task` type. Sharing one handle shares
one invocation; making two calls starts two children when demanded.

The [matrix example](examples/matrix.ts) snapshots a directory once and
compiles a freestanding C file for two architectures:

```ts
import { child, map, pipeline } from "@nebula/sdk"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"

const compile = pipeline("compile", (source: Artifact, target: string) =>
  exec(`compile-${target}`, {
    input: source,
    argv: ["clang", `--target=${target}-linux-gnu`, "-ffreestanding",
           "-c", "checksum.c", "-o", `${target}.o`],
    outputs: [`${target}.o`],
  }))

export default pipeline("matrix", () => {
  const source = snapshot()
  return map(["x86_64", "aarch64"], { concurrency: 2 },
    target => child(compile, source, target))
})
```

Run the full example from the repository root with Clang and `readelf`:

```sh
nebula run --db builds.db --id release-42 --allow-exec \
  --artifacts objects --source examples/matrix examples/matrix.ts
nebula inspect --tree --db builds.db --id release-42
```

- Declare child targets at module scope in the same bundle. They can be
  imported helpers, and need no catalog entry. Direct task arguments resolve
  in the parent. Arguments and results cross a JSON boundary; pass immutable
  artifact references rather than mutable workspaces or large file contents.
  Trailing `undefined` arguments are omitted so defaults apply. An
  `undefined` before another supplied value is an error. `null` passes
  through unchanged. A child returning `undefined` delivers `null`.
- With a named parent, each child has a stable run ID, its own signal inbox
  and a fresh VM. Send signals to the run that waits for them. For standalone
  recovery, `resume` the root with the original input and grants. An unnamed
  `run` manages the tree in memory. Standalone runs share `--jobs`, resource
  limits and step concurrency groups across the tree. Waiting for a child
  uses no worker slot, so a nested run works even with `--jobs 1`.
- The coordinator applies each child's own queue, priority and run group.
  Children use the parent's pinned code, execution identity and permissions.
  A suspended parent releases its VM and admission slot. Canceling a parent
  or letting it fail stops outstanding descendants. Child failure rejects
  the task; catch it in the parent or collect outcomes below. Step retries
  stay local to the child. Nesting is limited to 32 child levels.
- Open **Lineage** in the dashboard to see progress and navigate back to
  the invoking node. `inspect --tree` bounds expansion to eight levels,
  100 siblings per page and 500 descendants. Use `--after NEXT` with the
  returned cursor or inspect a subtree by ID. `GET /api/lineage?id=release-42`
  returns one generation, with `after` and `limit` for pagination.
  Trigger and artifact links are separate from ownership. A completion
  trigger starts independent automation; child runs do not fire it.

For a blocked tree, follow the `waits` entries down to the waiting run.
`pendingChildren` covers all pages. `childReady` means a child result
is ready for delivery. `wakeAt` is the recorded deadline in Unix
microseconds; an earlier receipt can make the run runnable now.
`signals` shows up to eight names, keys, deadlines and arrival times,
without payloads. If `moreSignals` is set, inspect that run without
`--tree`. An `indeterminate` sample identifies a dispatch at the journal
tail. Inspect the full run to check for older unresolved attempts.

### Collect failures in parallel

Use `all` to wait for every branch, or `settled` to inspect each outcome
even if some branches fail. Both take an array or an object of tasks.
Object keys become result names, with each field's TypeScript type inferred
independently. The join is lazy and passing the same task twice shares its
work.

```ts
const image = build(commit)
const checks = await settled({ unit: unit(image), lint: lint(image) })
if (checks.unit.status === "failed") throw checks.unit.error
if (checks.lint.status === "failed") throw checks.lint.error
return publish(await image)
```

Both checks are dependencies of `publish`, even though the last `await`
reads the earlier build result again. A selective rerun of either check
also reruns publication. `all` throws an `AggregateError` after all branches
settle if any failed. Native `Promise.all` can reject earlier and does not
record a join. `nebula check` warns about native Promise combinators when
it recognizes an array of tasks.

`Promise.race` selects a value without canceling the other branches.
A successful run waits for already dispatched work, including child runs
and pending retries. Returning with new, unjoined requests fails the run.

For larger lists, `map` bounds concurrency and stops taking new items on
failure. `mapSettled` keeps taking items up to the concurrency limit even
when earlier items fail. Awaiting the completed collection makes later
steps depend on every item. Independent items remain reusable even if
they ran in the same worker slot. Results are in input order:

```ts
const outcomes = await mapSettled(targets, { concurrency: 4 },
  target => child(compile, source, target))
return outcomes.map((r, i) => r.status === "passed"
  ? { target: targets[i], object: r.value }
  : { target: targets[i], failure: String(r.error) })
```

Import `mapSettled` or `settled` from `@nebula/sdk`. The failed case carries
`error: unknown`; convert it to a JSON value before returning it from a run.
Canceling the owning run still stops the collection.

Use an explicit callback for a one-argument step, for example
`map(files, { concurrency: 4 }, file => sha256(file))`. Both SDK helpers
pass the item and its index. Native `Array.map` also passes the whole array.

### Distribute a pipeline helper

An ordinary npm package can expose a pure entry point using the `nebula`
condition. For example, compile this TypeScript to ESM with declarations:

```ts
// index.ts in @acme/build-label
import { pipeline } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"

export const buildLabel = pipeline("build-label", async (revision: string) =>
  (await sha256(revision)).slice(0, 12))
```

```json
{
  "name": "@acme/build-label",
  "version": "1.0.0",
  "type": "module",
  "files": ["dist"],
  "peerDependencies": { "@nebula/sdk": "0.1.0" },
  "exports": {
    ".": {
      "types": "./dist/index.d.ts",
      "nebula": "./dist/index.js",
      "default": "./dist/index.js"
    }
  }
}
```

Use the SDK as a peer so Node simulations and your application share one
task resolver. With TypeScript and the SDK installed for development:

```sh
npx tsc --strict --module NodeNext --target ES2021 --declaration --outDir dist index.ts
npm pack
```

Install the resulting tarball in a different project with
`npm install /path/to/acme-build-label-1.0.0.tgz`. Import it normally:

```ts
import { pipeline } from "@nebula/sdk"
import { buildLabel } from "@acme/build-label"

export default pipeline("release", () => buildLabel("v1.2.3"))
```

Use exact subpaths such as `"./events"` for reusable decoders or webhook
providers. Keep I/O in a separate Node entry point **without** a `nebula`
condition. `@nebula/sdk/connector` and `@nebula/sdk/testing` are Node-only.
The same package can provide environments, typed step references, fixtures
and mocks. A step reference alone does not install a handler on a worker.

Install dependencies under the module root's `node_modules` before running
or publishing. Only explicit `nebula` exports are eligible. Within a package,
use relative imports confined to that package or import another opted-in
package at the same top level. Symlinked installs, nested version resolution
and wildcard exports are unsupported. Commit your lockfile and use `npm ci`
for reproducible installs. Nebula reads the static dependency closure at
compile time. A published revision carries the required sources, so the
coordinator and workers need neither npm nor access to the registry.

## Add a process handler

Turn a command into a step without rebuilding Nebula. For example, the
[JUnit pipeline](examples/junit.ts) sends XML to a Python 3 handler and
computes the number of passing tests. From the repository root:

```sh
nebula extension check examples/extensions/junit
nebula extension test examples/extensions/junit
nebula run examples/junit.ts --extension examples/extensions/junit
# {"total":2,"failed":1,"skipped":0,"passed":1}
```

`check` inspects the bundle without running it. `test` runs its fixtures.
`--extension DIR` grants **trusted host code** independently of `--allow-exec`,
`--artifacts` and container settings. Repeat the flag for more bundles.
The [invoice example](examples/invoice.ts) uses Node.js instead:

```sh
nebula run examples/invoice.ts --extension examples/extensions/invoice
# {"subtotal":597,"tax":49,"total":646}
```

In TypeScript, `extension("ci.junit", { input, output })` infers the argument
and return types from two synchronous decoders. Use the result like any
other step: `const counts = await summary(xml)`. A typed `step()` works
too. Publish the reference as a [pure package](#distribute-a-pipeline-helper)
and [test with typed mocks](sdk/README.md#publish-a-typed-extension-reference).
The operator installs the executable separately on each execution host.

For distributed runs grant the same bundles on `serve` and eligible agents.
`--no-local-exec` keeps the coordinator from running them. Inspect provider
versions and preview removal in **Agents → Extensions** or with
`nebula extension inspect ci.junit --since 24h`. See the
[handler guide](examples/extensions/README.md) for the JSON protocol,
conformance tests, replay pins and a complete remote example.

## Use secrets and resources

Give a process a file path without putting credentials in pipeline data.
For example, save this as `probe.ts`:

```ts
import { pipeline, secret } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"

export default pipeline("probe", () => exec("check token file", {
  argv: ["sh", "-c", 'test -s "$TOKEN_FILE"'],
  secretFiles: { TOKEN_FILE: secret("api-token") },
}))
```

In **Administration → Secrets & resources**, select a binding to inspect
its metadata, available agents, authorized identities and assigned steps.
Preview removal from selected agents or the entire fleet to see which
pipelines used it during the chosen history window. The preview simulates
a change; it never removes a binding or retrieves its secret value.

Point `--bindings` at operator configuration. Here the source is an
environment variable on the worker. Use an absolute `file` path instead
to rotate a protected file in place.

```sh
echo '{"secrets":{"api-token":{"env":"SERVICE_TOKEN"}}}' > probe.json
SERVICE_TOKEN=example-only nebula run probe.ts --bindings probe.json \
  --allow-exec --artifacts ./probe-objects
```

Use `resourceFiles` for a typed contract with settings and named secret
paths. The [signing pipeline](examples/sign.ts) requests
`resource("releases", "hmac.signer/v1")` and returns only a signature.
Try it with a Python 3 provider and handler:

```sh
nebula provider check examples/providers/demo
nebula provider test examples/providers/demo
nebula extension test examples/providers/signer --json
DEMO_PROVIDER_TOKEN=example-only nebula run examples/sign.ts \
  --extension examples/providers/demo --extension examples/providers/signer \
  --bindings examples/providers/bindings.json
```

The same options work with host or container `exec`, `extension` and
namespaced `step` handlers. Keep references out of arguments and results.
Mutable workspaces reject bindings. CPU, memory and disk reservations
still use `resources`. [Test with mocks](sdk/README.md#request-secret-and-resource-files)
without installing a provider.

Each authorized attempt gets fresh files outside the workspace. Containers
see a read-only mount. Bound commands skip caching and process logs are
suppressed. Trust the provider and consumer: they can disclose credentials,
including by copying them to outputs. Use provider-enforced expiry for
temporary credentials in case the worker dies before revocation.

For remote runs install matching grants on `serve` and eligible agents.
`--no-local-exec` lets you keep the credentials on the workers. Inspect
availability in **Agents → Resources** or use `nebula resources`. See the
[provider guide](examples/providers/README.md) for the JSON protocol,
leases, [permissions](#limit-execution-to-particular-machines), rotation
and removal forecasts.

## Wait and retry

Use the SDK's `sleep` to wait without occupying a worker. For example, save
this as `report.ts` to wait for a report and retry if it's still missing:

```ts
import { pipeline, sleep, step } from "@nebula/sdk"

export const read = step<() => string>("readText", {
  retry: { attempts: 4, delay: "1s", backoff: "exponential", maxDelay: "3s" },
})
export const digest = step<(text: string) => string>("sha256")

export default pipeline("report", async () => {
  await sleep("5m")
  return digest(read())
})
```

`attempts` includes the first call. If the read keeps failing, the delays
are 1, 2 and 3 seconds. The digest runs only after a successful read.
Consumers of the same handle share the attempts, and `catch` sees the final
failure. A successful return value such as `false` does not trigger a retry.

Durations accept whole milliseconds or strings with `ms`, `s`, `m`, `h`
or `d` units, such as `"1.5s"`. `delay` defaults to zero and `backoff` to
`"constant"`. `attempts` must be between 1 and 1,000.

Steps make one attempt by default. Opt in only for operations that can
safely be repeated. Cancellations, timeouts and invalid step inputs or
outputs do not trigger retries. A retry policy alone never repeats a step
whose outcome is unknown.

`step`, `extension` and `exec` accept the same `retry` options. For example,
retry only a command that reports temporary failure with exit code 75:

```ts
await exec("fetch", {
  argv: ["./fetch-release"],
  timeout: "10s",
  retry: {
    attempts: 4, delay: "1s", backoff: "exponential", maxDelay: "3s",
    jitter: true, when: { exitCodes: [75] },
  },
})
```

`jitter: true` spreads each wait over the upper half of the capped delay.
The first delay above is 500–1,000 ms; the third is 1,500–3,000 ms.
Replay uses the recorded deadlines. Omit `when` to retry ordinary handler
and process failures. `when.kinds` selects `"handler"`, `"process"` or
both. `exitCodes` alone selects process failures; together with both kinds
it narrows only process failures. Lists must be nonempty and distinct, with
exit codes from 1 to 255. Mutable workspace commands do not support retries.

### Handle a step failure

Import `isStepError` from `@nebula/sdk` to narrow a caught error or the
`error` of a failed `settled` outcome. The error describes the final
attempt after retries. For example, handle a specific process exit while
letting other failures propagate:

```ts
try {
  await exec("diff", { argv: ["diff", "expected", "actual"], input: tree })
  return { changed: false }
} catch (error) {
  if (!isStepError(error) || error.kind !== "process" || error.exitCode !== 1) throw error
  return { changed: true, step: error.step, attempt: error.attempt }
}
```

`exitCode` is optional. Attempts start at one; a queue timeout before
execution has attempt zero. A step timeout (`"timeout"`) is distinct from
waiting too long for a worker (`"queue-timeout"`). An ordinary handler
failure has kind `"handler"`. A failed `child()` reports a separate run's
failure, so `isStepError` returns false in the parent.

### Recover an interrupted step

If a host crashes after starting an operation, the operation may have succeeded
even though Nebula has no result. By default (`recovery: "stop"`), Nebula
refuses to run it again. For work you can safely repeat, opt in on `step`,
`extension` or `exec`:

```ts
const checksum = step<(text: string) => string>("sha256", { recovery: "repeat" })

await exec("compile", {
  input: source,
  argv: ["make", "-j8"],
  outputs: ["build"],
  recovery: "repeat",
})
```

Nebula looks for the original result first. A verified agent receipt wins.
If the outcome is lost, `"repeat"` permits **one** replacement attempt per
logical invocation, even across multiple restarts. It uses the original
inputs and scheduling constraints. This allowance is separate from ordinary
retries and preemption. Cancellation, invalid results and lost mutable
workspaces do not qualify. A second interruption exhausts the allowance.

For an external effect, use a service that deduplicates requests and returns
the original result. In a named run the handler can use
`engine.IdempotencyKey(ctx)`. Process handlers receive `idempotencyKey` in
the request; `exec` commands without a `cache` declaration receive the
same value as `NEBULA_IDEMPOTENCY_KEY`. Pass it to the service,
for example in its `Idempotency-Key` header. Nebula doesn't deduplicate
effects on that service's behalf.

The key is stable across retries, restarts and agent changes. Two calls with
identical inputs have different keys; awaiting the same task twice shares
one call. The key depends on the run ID and invocation ID, so use unique run
IDs across databases that send to the same service. An anonymous run has no
durable key. Cacheable commands and workspace operations receive no injected
key, even if the cache is bypassed.

### Read an execution outcome

By default, the CLI prints the pipeline's JSON result or a wait receipt.
A result can itself look like a receipt. Use `run --json`, `resume --json`
or `rerun --json` to read one object on stdout after successful flag
parsing. Logs and diagnostics stay on stderr. The object includes `id`
when the run ID is known.

| `status` | Fields | Exit |
| --- | --- | --- |
| `passed` | `result`: any JSON value, including `null` | 0 |
| `waiting` | `wakeAt`: Unix microseconds; optional `reason` | 0 |
| `accepted` | `id`: run accepted for execution by the coordinator | 0 |
| `failed` | `error.code` and `error.message` | 1 |

For example, `{"status":"passed","result":{"status":"waiting"}}`
is a completed run. Branch on `error.code` for failures: `command_failed`
for validation or setup, `execution_failed` for execution, and
`coordinator_failed` for request errors, rejection or an incompatible
response. Flag parsing errors use the usual CLI diagnostics. A successful
`rerun --dry-run` prints its JSON plan even with `--json`.

Attached `run --remote --json` requests a structured response from the
coordinator (`envelope: true` on submission, `X-Nebula-Result: v1` on the
response). The CLI fails if it cannot confirm support. Check the run ID
before resubmitting after a request error. `run --remote --detach` and
`rerun --remote` report acceptance (HTTP 202); inspect the run for its
final result.

### Resume automatically

Try the [five-second reminder](examples/reminder.ts) with a fresh run ID:

```sh
go run ./cmd/nebula run --db runs.db --id break-1 examples/reminder.ts
go run ./cmd/nebula serve --db runs.db
```

Once only timers or external waits remain, a named run saves its deadlines, prints
`{"status":"waiting","wakeAt":…,"reason":"sleep"}` and exits successfully.
`reason` identifies a sleep, retry, signal or child run. `wakeAt` is the
next deadline in Unix microseconds. `serve` watches the database and wakes
due workflows, even if you start it after the deadline. After the reminder
appears, stop the service with Ctrl+C. To retrieve the final JSON result:

```sh
go run ./cmd/nebula resume --db runs.db --id break-1 examples/reminder.ts
```

You can use `resume` without a service. Before the deadline it reports the
same wait. After the deadline it continues from recorded results. An unnamed
run waits in the current process and its `--timeout` includes that wait.

Each service handles **one exact set of grants**. For the report pipeline
above, supply the same `--file path/to/report` to `run` and `serve`. For
builds, match `--source`, `--artifacts`, host and container grants, network
permission and any `--environment` overrides. Supply all original
`--extension` bundles, including their fixtures, and the original
`--bindings` contracts. Values may rotate behind the same selectors.
With no grants, `serve` wakes only grant-free runs. It uses the saved module
sources and input; editing a file cannot change a suspended workflow.
Use `--allow-exec` only with a trusted database and trusted pipelines.
Without `--listen`, each service wakes one run at a time and bypasses the project cache. The
shorter of the run and service timeouts applies to each wake (both default
to 30 seconds).

### Wait for an external event

A trigger starts a new run. A **signal** continues an existing run. Use the
same primitive for a callback from a test service, a payment or a review.
The external service handles interaction and policy. The pipeline decides
what a message means.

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

In a real pipeline, send `run.id` (from `@nebula/sdk/events`) and a unique
request key to the service in a step. An answer can arrive before that step
returns. Nebula keeps it in the named run's durable inbox until the matching
wait. When only waits remain, the VM exits and no worker is reserved.
Close mutable workspaces first. The signal deadline is independent of the
active execution timeout.

Try the [external review example](examples/signals/release.ts) locally. Its
request step just logs the address so you can play the external service:

```sh
go run ./cmd/nebula run --db review.db --id release-42 examples/signals/release.ts
go run ./cmd/nebula signal --db review.db --id event-1 --key v1.0 \
  --data '"approved"' release-42 review.completed
go run ./cmd/nebula resume --db review.db --id release-42 examples/signals/release.ts
```

The result is `{"version":"v1.0","outcome":"ready"}`. Use a fresh run ID to
try `"rejected"`. With `serve --db review.db`, the service resumes matching
standalone runs automatically. With a coordinator, omit `--db` on `signal`
and use `--server URL` or `NEBULA_SERVER`, as for `launch`.

- `signal(name, decode)` returns a callable. Calling it creates a lazy task;
  awaiting the same task twice shares its resolution. Use a different key
  for each new request with the same name in one run. You can wait for
  several tasks concurrently with `all([a, b])`.
- `timeout` is required. A message accepted **strictly before** the deadline
  wins even if recovery occurs later. The result is `{status: "received", data}`
  or `{status: "timeout"}`. The synchronous decoder runs in the pipeline;
  a thrown error rejects the task after consumption. For validation **before**
  acceptance, use a source decoder too.
- `--id` on `signal` identifies the message, not the run. Retry the same
  message with the same ID and content. Conflicting reuse and a second
  message for the same address are rejected. Only started, nonterminal runs
  accept new messages. A rerun has its own inbox.
- Signal names use letters, digits, `.`, `_` and `-`, start with a letter
  or digit and are at most 100 ASCII characters. IDs and keys must be
  nonblank, NUL-free and at most 256 UTF-8 bytes. The 64 KiB per-message
  limit counts compact UTF-8 JSON for `data`, including quotes, without
  expanding `<`, `>` or `&`. A run can store up to 1 MiB across at most
  256 accepted messages.
- **Run details** shows the name, key, deadline and outcome. Keep secrets
  out of keys. The message itself is private recovery data, even with
  `--previews`. Values the pipeline subsequently logs, returns or passes
  to steps follow normal visibility rules. **Insights** reports summed
  signal wait time separately from execution and queue time.

With the `signal` grant on the target pipeline, `POST /api/signal` accepts
`{"run":"release-42","name":"review.completed","key":"v1.0","id":"event-1","data":"approved"}`
with `X-Nebula-Action: schedule` and coordinator authentication. It returns
HTTP 202 with the ID and `accepted` or `duplicate` after durable handoff.
An administrator sees 404 for an unknown run; a scoped caller sees 403 for
an unknown or unauthorized run. A closed address or conflicting ID returns
409. Keep the entire request within 80 KiB and resend the same bytes on
retry. Shared runner credentials cannot send signals. External producers
can also use a scoped source credential.

### Route a source to a wait

A launch can be accepted before its first journal entry. In that interval
a routed signal returns `503` with `Retry-After`. Resend the same source
event ID and content. An unknown target, failed launch or closed run
returns `422`. The same 64 KiB limit applies to routed signal data.

The [project example](examples/signals/nebula.ts) maps a provider's payload
to `{runId, key, data}` and restricts delivery to one pipeline and signal:

```ts
export default project({
  name: "signals",
  pipelines: { release },
  sources: { reviews },
  signals: { result: reviews.route("review.finished", release, reviewed) },
})
```

```sh
export REVIEW_KEY="$(openssl rand -hex 32)"
go run ./cmd/nebula serve --project examples/signals --db signals.db
```

In a second terminal, run `go run ./cmd/nebula launch signals/release`.
Set `RUN` to the returned run ID, `NEBULA_SOURCE_URL` to the endpoint from
**Triggers → Sources → reviews** and `REVIEW_KEY` to the same credential:

```sh
curl "$NEBULA_SOURCE_URL" -H "Authorization: Bearer $REVIEW_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"id":"review-32","type":"review.finished","data":{"runId":"'"$RUN"'","version":"v1.0","decision":"approved"}}'
```

Each source event type can have one signal route alongside ordinary `.on`
subscriptions. A route is part of receipt admission: if the target is invalid,
outside the configured pipeline or already closed, the entire new event is
rejected. Retrying an accepted event with its original ID recovers the receipt.
The producer cannot choose a different pipeline or signal name.

For [tests](examples/signals.test.ts), inject an answer at a virtual time
relative to the start of the run. Omit it to test the full 48-hour timeout:

```ts
const result = await simulate(release({ version: "v2" }), {
  runId: "release-42",
  overrides: [mock("log", null)],
  signals: [{ signal: reviewed, key: "v2", after: "2h", data: "approved" }],
})
```

## Schedule work across runs

[examples/scheduling.ts](examples/scheduling.ts) runs directly with
`go run ./cmd/nebula run examples/scheduling.ts`. To share capacity across
pipelines, start one coordinator for a database. It includes a local agent
and the dashboard at [127.0.0.1:7331](http://127.0.0.1:7331):

```sh
npm run build:cli -- -o /tmp/nebula
/tmp/nebula serve --listen 127.0.0.1:7331 --db cluster.db --cpu 4 --memory-mib 4096
```

In another terminal:

```sh
/tmp/nebula run --remote --id checks-1 examples/scheduling.ts
/tmp/nebula cluster
```

`--remote` submits the static module closure and input. `--detach` returns the
accepted ID immediately. The coordinator supplies the host grants, database and
artifact store. Use `--server URL` or `NEBULA_SERVER` for a different address.
For execution, an explicit `--server` requires `--remote`. Setting
`NEBULA_SERVER` alone leaves local runs local. `cluster [RUN]` accepts
`--server URL` before or after the optional run ID.
The execution timeout includes queue time; for longer builds raise the
pipeline or `run --timeout` budget and the `serve --timeout` ceiling.
A submitted run that suspends wakes on a coordinator
with matching grants and the same `--no-local-exec` setting. Restart that
coordinator to recover submitted runs. Standalone `resume` and plain `serve`
are for local runs.

```ts
import { map, pipeline, step } from "@nebula/sdk"

const hash = step<(value: string) => string>("sha256", {
  resources: { cpu: 0.25, memory: "8MiB" },
  concurrency: { group: "checksums", limit: 4 },
})

export default pipeline("checks", (values: string[]) =>
  map(values, { concurrency: 8 }, value => hash(value)),
  { priority: "normal" },
)
```

`map` keeps at most eight callbacks in flight here and returns results in
input order. The shared `checksums` permit allows four attempts at a time
across runs. A group can also be a function of the resolved step arguments.
All users of a live group must agree on its limit. `simulate()` honors permits
and exposes normalized requests on `trace[i].scheduling`.

- **Resources:** `step` and `exec` accept `resources` and `requires`.
  Set workspace defaults in the third argument to `workspace(tree, body, options)`;
  an individual `ws.exec` can override them. CPU is in cores, down to 0.001;
  default 1. Memory and disk accept bytes or `KiB`, `MiB`, `GiB`, `TiB`.
  Their default request is zero. A zero capacity for either is unmetered.
  `--slots` limits attempts separately. A workspace retains disk and agent
  affinity between commands, releasing CPU, memory, slots and step permits.
- **Placement:** `requires: { os: "linux", arch: "amd64", pool: "build",
  labels: ["gcc"] }` requires every listed constraint. Use Go OS/architecture
  names. A standalone run rejects an impossible request. A coordinator can
  wait for a matching agent. `snapshot()` and `readText` use the coordinator's
  explicit directory and file grants.
- **Priority:** `--queue` and `--priority` override root pipeline defaults.
  Nested work inherits them. `critical` can bypass queue shares, `high`
  gets preference in its queue, `normal` and `low` age up to `high`, and
  `idle` only gets spare eligible capacity. Only submit trusted pipelines;
  an authorized submitter can request critical priority.
- **Run groups:** a root pipeline option such as
  `concurrency: { group: branch => "deploy:" + branch, policy: "latest" }`
  gates entire active runs. `queue` serializes them, `reject` fails when busy,
  `latest` keeps the active run and newest waiter, and `cancel-previous` also
  asks the active run to stop. A suspended run releases the gate and reacquires
  it in queue order on wake, without repeating a supersession decision.
  A child joining a group held by an ancestor queues behind it.
  Superseding a different pipeline's runs requires operator access
  to that pipeline. These policies are separate from step permits.

### Add an agent

The coordinator and agents negotiate **v6** or **v5**. Both send command
inputs only at authorized start and scope artifact transfers to that
assignment. Offers still carry the pinned execution environment.

#### Enroll a worker in a live pool

Open **Infrastructure → Worker pools** or use an administrator session:

```sh
nebula pool create build --max-agents 8
nebula agent invite builder-01 --pool build --ttl 15m
```

The second command prints a single-use token for that name and pool. The
default lifetime is 15 minutes, at most one hour. Reissuing replaces the
previous invitation. Deliver the token privately to the worker as
`NEBULA_ENROLL_TOKEN`. On the worker:

```sh
nebula agent enroll --server https://ci.example.org --name builder-01 \
  --token-env NEBULA_ENROLL_TOKEN --dir ./builder-state
unset NEBULA_ENROLL_TOKEN
nebula agent --connect https://ci.example.org --name builder-01 \
  --dir ./builder-state --cpu 4 --labels gcc --allow-exec
```

Reuse that private directory and coordinator URL on restart. The worker keeps
its own credential in `agent-credentials.json`. If client certificates are
required, supply `--tls-cert` and `--tls-key` to both commands. Worker
capabilities still depend on host flags. For PostgreSQL replicas using only
live enrollment, set `"agents": {}` in each deployment's bootstrap file.

To reassign an enrolled worker, put it in maintenance and wait for its work,
workspace pins and receipts to clear. The pool change forces a new handshake
and preserves existing holds:

```sh
nebula pool create testing
nebula maintenance enter builder-01 --wait
nebula agent move builder-01 --pool testing
nebula maintenance exit builder-01
```

`nebula agent disable builder-01` blocks new connections and work. An existing
connection can finish authorized attempts. `nebula agent enable builder-01`
restores eligibility. Offline and disabled registrations still count toward
`maxAgents` (zero means unlimited). To retire a worker, wait for clearance,
disable it and run `nebula agent revoke builder-01`. This releases its seat
and permanently invalidates the credential. Reusing the ID requires a fresh
invitation and a new private directory.

#### Deployment-managed credentials

For a two-process build on one machine, set the same `NEBULA_AGENT_TOKEN`
in both terminals. Use a fresh private directory for each agent. This example
keeps the checkout on the coordinator and runs all processes on the worker:

```sh
# Coordinator
/tmp/nebula serve --listen 127.0.0.1:7331 --db builds.db \
  --source examples/hello --artifacts ./build-objects --allow-exec --no-local-exec

# Worker
/tmp/nebula agent --connect http://127.0.0.1:7331 --name builder \
  --dir ./builder-state --cpu 4 --labels gcc --allow-exec

# Submit from a third terminal
/tmp/nebula run --remote --id build-1 examples/workspace.ts
```

For the [isolated build](examples/isolated.ts), replace `--allow-exec` with
`--container-runtime docker` on **both** processes and submit `examples/isolated.ts`
instead. The coordinator can use a different runtime from the worker. With
`--no-local-exec` and explicit image digests, the coordinator needs neither a
local runtime nor registry access. A tag still needs a CLI for resolution.
The submitting client supplies code, not execution grants.

For different machines, use HTTPS. A non-loopback listener requires
`--tls-cert`, `--tls-key` and `NEBULA_TOKEN`. Set `NEBULA_TOKEN` on the
submitting client or use `nebula login`. Agent credentials are separate.
A coordinator `--config` can restrict agent IDs, credentials and pools
and seed [scheduling limits](#manage-a-coordinator):

```json
{
  "agents": { "builder": { "pool": "build", "tokenEnv": "BUILDER_TOKEN" } },
  "queues": { "ci": { "weight": 3, "maxConcurrentRuns": 8 },
              "batch": { "weight": 1 } },
  "localPool": "general",
  "maxRuns": 128,
  "maxReady": 100000,
  "preemptForCritical": false
}
```

Set `BUILDER_TOKEN` on the coordinator and its value as `NEBULA_AGENT_TOKEN`
on `builder`. Use distinct secrets. Rotate the environment value or set
`"disabled":true` on the agent and restart the coordinator to revoke enrollment.
Without an `agents` map the shared token enrolls workers in `general` for
unrestricted execution only; it cannot establish a trusted individual ID.
The `default` queue always exists. Use one execution trust domain per
coordinator: agents retain local caches, `--allow-exec` permits host processes
and trusted pipeline authors can influence what data a command receives.
Resource requests account for capacity; they do not sandbox a command.

### Inspect and control scheduling

Under **Infrastructure**, open **Agents** to check capacity and filter by
pool, state, platform, health or labels. Select an agent to inspect its work,
capabilities and recent events. Before stopping a worker, enter maintenance
and wait for **Safe to stop**. A manual drain alone doesn't grant clearance:
attempts, pinned workspaces and unacknowledged receipts can still need that
worker. **Maintenance** also shows active holds, removal impact and the
upgrade planner.

Open **Queues** to compare running and waiting steps. The combined chart
uses samples collected while this page is open. Choose a window of 5, 15
or 30 minutes. A gap of more than ten seconds starts a new series.
Select a queue for its admission settings and the last 30 minutes of
activity, sampled about every
five seconds since this coordinator started leading. The chart starts fresh
after a restart or failover. Select a waiting step to see its requirements,
priority changes and placement decision for each registered agent. Ready
steps are paged oldest first, 50 at a time; the search applies to that page.
Steps assigned to an agent still count as queued until execution starts.
**Live runs** includes runs waiting for admission, even if they don't hold
any slots. Follow a run link to see its graph, logs and physical attempts.
The CLI exposes the same controls:

```sh
/tmp/nebula explain build-1
/tmp/nebula priority build-1 high
/tmp/nebula drain builder       # undrain builder to admit new work
/tmp/nebula pause ci            # unpause ci to resume
/tmp/nebula cancel build-1
```

By default, higher priority only changes the next admission. `--reserve-cpu 1`
keeps one core for critical work. On Linux, `--cgroup-root DIR` on the agent
or local coordinator enables process quotas under an already delegated cgroup
v2 subtree. Enable the CPU controller, plus memory for memory limits.
`cpu: { min: 1, preferred: 4 }` lets a command borrow spare CPU. The agent
applies lower quotas before starting a neighbor. Without cgroups the minimum
is accounted and the preference guides placement. Disk is accounting only.

Only a step explicitly marked `preemption: "restart"` may be interrupted for
rescheduling. Use it for work safe to repeat from scratch. `nebula preempt ID`
requests one such interruption. `preemptForCritical` enables automatic reclaim
when stopping one eligible attempt would make critical work fit. The executor
must confirm cancellation. Each invocation has two preemptions, independent of
its ordinary retry policy. Mutable workspace commands cannot opt in.

A waiting offer is safe to reschedule. Agents save unacknowledged results
under `--dir` and reconnect automatically. After authorization, Nebula looks
for a recorded outcome or a verified, unexpired agent receipt before applying
the [recovery policy](#recover-an-interrupted-step). A lost connection or
expired lease does not prove a command stopped. Opt in only if overlapping
attempts are safe. Allow time for the 30-second agent lease in both execution
timeouts. Lost live workspaces still require a new run.

### Take an agent out of service

Use **Infrastructure → Agents** or the CLI as a coordinator administrator. Set
`NEBULA_SERVER` or pass `--server URL`. A scoped operator with agent
management rights can also `drain` or `undrain` a single agent.
For a single ID, both commands return JSON `true` on success with or
without `--json`. Scripts that previously read a fleet view from
`drain ID --json` can follow up with `agent inspect ID --json` or
`agents --json` if authorized. Filtered operations still return fleet views.

```sh
nebula agents --pool ci --label linux
nebula agents --unhealthy
nebula agent inspect builder
nebula maintenance plan --pool ci --batch-size 2 --since 24h
nebula maintenance enter builder --wait --timeout 20m
# Once in maintenance, service the machine and reconnect with the same --dir.
nebula agent inspect builder
nebula maintenance exit builder
```

Inventory includes disconnected agents, the last advertised capacity,
reserved and used resources, a scheduling configuration fingerprint and
the last 12 connection or health events. Zero memory, disk or slot limits
mean unmetered. Resource usage here means scheduler reservations.
`--pool`, repeated `--label` and `--unhealthy` intersect. Bulk controls
apply to all matching remote IDs, including offline ones. Name `local`
explicitly to change the embedded executor.

Choose the hold that fits the operation:

| Control | Effect | Release |
| --- | --- | --- |
| `maintenance enter builder` | Stop new placements; let pinned workspace operations finish. | `maintenance exit builder` |
| `drain builder` | Block all new placements, including workspace continuations. | `undrain builder` |
| `quarantine builder` | Independently isolate a suspect machine from placement. | `unquarantine builder` |

These controls survive restarts. They do not cancel active commands.
Only **maintenance** means the agent is clear to stop. While draining,
check active attempts, pinned workspaces, other holds and pending
receipts. `--wait` reports changing blockers; a timeout leaves the hold
in place. Releasing maintenance or quarantine requires a connected,
healthy agent with its work reconciled. A hard hold on an existing
workspace can prevent it from finishing. Clear that hold after resolving
the issue, or cancel the affected run.

Plans replay completed historical graphs on the current fleet, removing
one batch for the whole window. Recent completions may take a few seconds
to appear in analytics. Compare throughput, queue depth, P95
and unfinished work. A stalled pipeline had arrivals and no completions
in that window. Without history, check warnings about losing the last
provider of a label, pool or handler. A maintenance plan is read-only;
enter and exit one batch at a time.

### Roll out compatible agents

Use an explicit build version for each rollout. Obtain the manifest from
the **target** binary. Nebula manages admission and verification; your
deployment system installs the binary.

```sh
./next/nebula version --json > target.json
nebula upgrade check --pool ci --manifest target.json
nebula upgrade plan --pool ci --manifest target.json --batch-size 3 --since 24h
nebula upgrade start --pool ci --manifest target.json --canary 1 --batch-size 3
nebula upgrade status
# Wait for maintenance, replace only the listed agents, then check status.
nebula upgrade advance
```

`nebula upgrade plan --version V` can preview an unknown release, but starting it
requires the manifest. Omit the target to bring agents to the coordinator
build. `check` returns nonzero for blockers. The first batch defaults to
one canary. `--min-available N` counts healthy agents accepting work in
the selected group, including those already upgraded. By default the
largest batch may be unavailable, with at least one survivor in a group
of two or more. A single-agent selection may go fully offline.

Repeat `status`, external installation and `advance` for each batch.
`advance` verifies the build, protocol, health, scheduling fingerprint
and pending work before releasing the batch. If capacity falls short
between batches, restore it and advance from `ready`. For automation,
pass `--revision N` from `upgrade status --json` to `advance` or `abort`.
`upgrade abort` stops progression and retains existing holds; inspect
the agents and explicitly exit maintenance when safe. See the
[deployment runbook](deploy/README.md#maintenance) for rollback.

### Check a live coordinator

```sh
nebula doctor --server https://ci.example.org --json
```

Checks include leadership, database reads, the most recent 32 runs,
recovering attempts, agent availability, version skew, certificate
expiry, missing or mismatched extension providers, scheduling pressure
and artifact access. Artifact checks open
the local directory and, for S3, verify the ownership marker. Warnings
include suggested steps; errors also set a nonzero exit status. Use
`nebula doctor` without `--server` for the offline database check.

### Stop and restart a coordinator

On SIGTERM or Ctrl+C, a coordinator stops admitting runs and returns
503 from `/readyz` and new launch requests. It keeps agent connections
open while active runs finish or reach a durable wait. Set
`serve --shutdown-grace 30s` to change the default five seconds; `0s`
skips the grace period. Execution timeouts still apply. Allow extra time
for process cleanup and journal commits after the grace period.

Work still queued without execution authorization can resume on restart.
In SQLite mode, attempts still executing when grace expires are stopped.
Nebula records their outcomes where possible. That can cancel a run or leave an
uncertain effect. Check the original ID before submitting anything again,
especially if the client lost its response. To stop a particular run,
use `nebula cancel RUN`.

Restart with the same binary, database, artifact store, grants and
`--no-local-exec` setting. Keep each agent's name and `--dir` for receipt
recovery. For planned agent restarts, use
[`nebula maintenance enter AGENT --wait`](#take-an-agent-out-of-service).
Holds and queue pauses survive coordinator restarts.

| Symptom | What to check |
| --- | --- |
| Launch returns 429 | `maxRuns` (default 128) limits active runs, including group waiters. Honor `Retry-After`. Accepted restart work gets the next available slots. |
| Active runs exceed `maxRuns` | Lowering the limit lets accepted work drain. At restart, owners of outstanding remote permits may temporarily exceed the limit to reconcile receipts. Other work waits for a slot. |
| `scheduler ready limit exceeded` | A batch would exceed `maxReady` (default 100,000 ready attempts). Bound fan-out with `map` or reduce competing work. |
| Queued or waiting for a worker | `nebula explain RUN` shows placement constraints. Check agent grants, paused queues, labels and capacity. |
| A signal arrived but nothing resumed | Inspect `--tree` for the owning child, key and deadline. Check that the service has the original grants and access to the same database. |
| Uncertain effect or missing artifact | Check the external system using the invocation's idempotency key. Run `nebula verify --db runs.db --artifacts objects` and follow the [recovery rules](#recover-an-interrupted-step). |

## Run a high-availability coordinator

`nebula run pipeline.ts` still works without any services. A single
`serve --db` uses SQLite. For failover, run two or more copies of the same
binary against one PostgreSQL primary. Clients and agents use one routed
HTTPS address. The [deployment guide](deploy/README.md) includes Compose,
systemd, Kubernetes, TLS, credential rotation and recovery procedures.

Use the [named agent config](deploy/config.json), a dedicated PostgreSQL
database and a fresh [S3 prefix](deploy/s3.json). Supply `NEBULA_TOKEN`,
`BUILDER_TOKEN`, `NEBULA_POSTGRES_URL`, `NEBULA_S3_ACCESS_KEY` and
`NEBULA_S3_SECRET_KEY` from the coordinator's environment. With temporary
credentials also set `NEBULA_S3_SESSION_TOKEN`. Start this on each host,
changing `west` to a unique replica name:

```sh
nebula serve --listen :7331 --postgres --replica west \
  --config /etc/nebula/config.json --no-local-exec --allow-exec \
  --s3-config /etc/nebula/s3.json --artifacts /var/cache/nebula \
  --tls-cert /etc/nebula/tls.crt --tls-key /etc/nebula/tls.key
```

Route traffic to the replica returning **204 on `GET /leaderz`**.
`GET /livez` returns 204 on standbys too. A standby rejects application
requests with 503 and `Retry-After`. Give `builder` its own persistent
directory, `NEBULA_AGENT_TOKEN` matching `BUILDER_TOKEN`, and the same
execution grant. To require client certificates on agent routes, add
`--agent-ca FILE` to `serve` and `--tls-cert FILE --tls-key FILE` to `agent`.

```sh
nebula agent --name builder --dir /var/lib/nebula-agent \
  --connect https://nebula.example.com:7331 --allow-exec

# From a client with NEBULA_SERVER and credentials configured:
nebula run --remote --id smoke-1 deploy/smoke.ts
nebula cluster
```

- **Portable submissions.** Publish bundles or use `run --remote`. HA mode
  requires `--no-local-exec` and an explicit `agents` map. Omit `--db`,
  `--file`, `--source` and watched `--project` directories. Keep grants and
  scheduling settings identical on every replica.
- **Artifacts.** With `--s3-config`, `--artifacts` is a private disposable
  cache. Both coordinators and agents must reach the bucket. Only the
  coordinator needs S3 credentials. S3 also works with a single SQLite
  coordinator. Without S3, PostgreSQL replicas that use artifacts must
  mount the same durable volume at the same path. The volume marker and
  S3 ownership marker belong in backups.
- **Handoff.** A new leader restores permits before accepting work. A live
  agent can continue an exact, unexpired authorization without another
  start. It keeps commands running for up to 15 seconds after disconnect
  and remains drained while handling adopted work. Set both `serve --timeout`
  and `run --timeout` to cover the build and reconnection time. Unconfirmed
  effects still follow the step's [recovery policy](#recover-an-interrupted-step);
  mutable workspaces cannot move between sessions. Check the original ID
  after a disconnect. External effects still need idempotency.
- **Operations.** Open **Infrastructure → Agents** for the current leader,
  epoch, recent replicas, recovery, storage traffic and failovers. Use
  [offline maintenance](deploy/README.md#offline-verification-and-cleanup)
  for shared objects. Preserving acknowledged commits across database
  failover requires synchronous replication and fencing the old primary.

## Test a pipeline in TypeScript

For an external project, install the **matching** `@nebula/sdk` package for
editor completions, declarations and simulation. To try the development
SDK before a registry release, run `npm ci` and `npm run pack:sdk` in the Nebula
checkout, then in the generated project:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
npm run check
npm test
```

Import the same pipeline the CLI runs. In the test, use `@nebula/sdk/testing`
to supply handlers and inspect their calls. The generated examples use
`node:test`; the simulation and assertion helpers also work with Vitest.
From the repository root with Node.js 22.18+ and npm:

```sh
npm ci
npm test
```

`npm run check` runs just the TypeScript checks. The CLI uses esbuild to strip
types, so it doesn't run the type checker itself.

For example, save this as `examples/build.test.ts` to test the [C build](examples/build.ts)
without a compiler, checkout or artifact store:

```ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { exec, snapshot } from "@nebula/sdk/build"
import { mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"

test("both builds share one source snapshot", async () => {
  const tree = { kind: "tree", digest: "fixture", size: 10 } as const
  const result = await simulate(build(), {
    overrides: [
      mock(snapshot, tree),
      mock(exec, (command, { name }) => {
        if (command.outputs) return { ...tree, digest: name }
      }),
    ],
  })

  assert.equal(result.status, "passed")
  assert.equal(result.calls(snapshot).length, 1)
  assert.equal(result.output.release.digest, "build-release")
})
```

- `mock(stepReference, fixture)` accepts a typed value, an `Error`, or a sync
  or async function. Use a registry name such as `mock("readText", "hello")`
  for a private step. A missing mock fails the simulation. For builds, mock
  `snapshot` and the operations you use: `exec`, `workspace.exec` or
  `workspace.snapshot`. See the [workspace tests](sdk/workspace.test.ts).
- Mock functions receive the resolved arguments, then invocation metadata.
  For example, `mock(compile, (tree, mode) => ({ ...tree, digest: mode }))`
  infers both parameters from the step signature.
- `result.calls(stepReference)` lists actual calls in dispatch order, with
  arguments, outputs or errors. `result.calls(compile)[0].args` is a typed
  `[Artifact, Mode]` tuple. Single-input calls also expose `.input`.
  For extensions, mocks supply the raw handler response and `.output`
  records it before the SDK decoder runs. Specify
  `extension<Input, Result, Wire>` when decoding changes the shape.
  `result.trace` includes pipelines, joins and blocked steps.
- Each simulation has its own mocks and task results. You can reuse the same
  lazy task in concurrent tests. Node runs the pipeline and mock code directly;
  use the CLI to check VM restrictions, process execution and recovery.

`simulate` advances a virtual clock through sleeps and retries. With the
report pipeline above, the following test covers five minutes of waiting
and three retry delays without sleeping in real time:

```ts
import assert from "node:assert/strict"
import { mock, simulate } from "@nebula/sdk/testing"
import report, { digest, read } from "./report.ts"

const result = await simulate(report(), {
  overrides: [
    mock(read, ({ attempt }) => {
      if (attempt < 4) throw Error("not ready")
      return "report contents"
    }),
    mock(digest, "fixture-digest"),
  ],
})
assert.equal(result.elapsedMs, 306_000)
assert.deepEqual(result.calls(read).map(c => c.elapsedMs),
  [300_000, 301_000, 303_000, 306_000])
```

`result.calls(read)` lists physical attempts. They share one invocation ID
and one entry in `result.trace`. See the [timer tests](sdk/durable.test.ts).

### Test a parent and its children

`simulate` runs the real child orchestration by default. Give it mocks for
the leaf steps, or replace one child declaration to test the parent alone:

```ts
import { child, pipeline } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"
import { assertCalls, assertChildRuns, mock, mockChild, simulate } from "@nebula/sdk/testing"

const digest = pipeline("digest", (text: string) => sha256(text))
const release = pipeline("release", () => child(digest, "v1"))

const tree = await simulate(release(), { overrides: [mock(sha256, "abc")] })
assertChildRuns(tree, digest, [["v1"]])
assertCalls(tree.calls(digest)[0].result!, sha256, [["v1"]])

const parent = await simulate(release(), { overrides: [mockChild(digest, "abc")] })
assertChildRuns(parent, digest, 1)
```

`result.calls(pipeline)` lists direct children in dispatch order, with
resolved arguments and run IDs. Only real children have a nested `.result`.
Mocks match the pipeline declaration, so inline calls and other pipelines
with the same name still run. Children share virtual time but keep separate
traces, attempt histories and fixture sequences.

For optional, defaulted or rest parameters, use
`mockChild(greet, { withArgs: ([name = "world"], info) => name })`.
The first parameter is always the argument tuple and the second is
metadata, even when the child receives no arguments. Positional mock
callbacks remain available for fixed signatures and schema inputs.

### Reuse mocks and check dependencies

```ts
import { step } from "@nebula/sdk"
import { readText } from "@nebula/sdk/steps"
import { assertCalls, assertDependsOn, mock, mockSequence, mockSet, simulate } from "@nebula/sdk/testing"

const publish = step<string, string>("publish", { retry: { attempts: 2, delay: "1s" } })
const defaults = mockSet(mock(readText, "v1"), mock(publish, "sent"))
const result = await simulate(publish(readText()), {
  overrides: mockSet(defaults, mockSequence(publish, Error("busy"), "sent")),
})
assertCalls(result, publish, [["v1"], ["v1"]])
assertDependsOn(result, publish, readText, "data")
```

`mockSet` lets later entries override previous ones by handler name. A plain
array still rejects duplicates. Each simulation starts each sequence at its
first fixture, including when tests run concurrently. Physical calls consume
fixtures in dispatch order and repeat the final one. `assertCalls` accepts
an expected count or argument tuples. `assertDependsOn` checks a direct edge;
pass a particular call or trace row to distinguish repeated invocations.
Both throw standard Node assertion errors. Argument mismatches show the
first differing path and assertion location. See [testing a nested build](sdk/README.md#test-a-nested-build-directly)
for reusable `Fixture<typeof stepRef>` callbacks, named `mockBuild` commands,
`mockWorkspace` and direct tests of inner pipelines.

Set `cancelAt: "500ms"` in this example to interrupt the retry backoff. The
simulation returns a failed result with an `AbortError` before the second
call. Cancellation wins ties with virtual deadlines and signal deliveries.
It drains active mocks and does not impose a real-time timeout on test code.

To test a lost result, let a mock perform the effect, then interrupt the
attempt before the pipeline receives its response:

```ts
const result = await simulate(release("v1"), {
  runId: "release-42",
  overrides: [mock(publish, (version, { idempotencyKey }) =>
    registry.publish(version, idempotencyKey))],
  interruptions: [{ step: publish, after: "execution" }],
})
```

The [runnable registry example](examples/recovery.test.ts) checks that two
attempts use one receipt and a new run creates a separate release. Use
`attempt: 2` in the interruption to target the second physical attempt.

See the [example tests](examples/pipelines.test.ts) and [SDK tests](sdk/testing.test.ts)
for failure handling, shared tasks and nested pipelines.

## Watch a run

After [building from source](#build-from-source), start the dashboard in
one terminal:

```sh
go run ./cmd/nebula ui --db runs.db
```

Open [127.0.0.1:7331](http://127.0.0.1:7331). In another terminal, from the
same directory, run the C example with `make` and `cc` on your `PATH`:

```sh
go run ./cmd/nebula run --db runs.db --id build-01 --jobs 2 --previews \
  --allow-exec --source examples/hello --artifacts ./objects examples/build.ts
```

The standalone dashboard opens on **Runs**. Search by pipeline name or
run ID, filter by phase, and use **Older** and **Newer** to browse 50 runs
at a time. Select a run to open it. It stays live as new runs arrive,
even after it leaves the first page.

The standalone dashboard reads the journal and worker heartbeats. Open
a run and click the status beside the run ID to see step counts, timing
and the recorded revision. The **Run** tab in **Properties** shows these
details alongside the current view. For live queue filters and placement
reasons, use the [coordinator dashboard](#manage-pipelines-from-the-dashboard).

- **Developer** opens first. Use the tabs below the run ID to switch
  views. When a tab has focus, use `←` and `→` to change views or
  `Home` and `End` for the first and last views. On narrow screens,
  open **More** for the remaining views.
  Choose **Filter steps** to search or press `J` and `K` to move between steps.
  On small screens, tap the current step name to open the step list.
  Selecting a step pins it across views. Choose **Follow active step**
  to track live work again, even across pages.
- With log access, you see up to 16 KiB from the latest attempt. Choose
  **Load full logs** for earlier output or attempts. For a completed step
  without logs, look for its output preview or execution details. Open
  **Properties** and choose **Step** for timing, dependencies and resource
  usage. The panel follows your selection as you move between steps.
- **Graph** shows the selected step in context. Solid lines show
  data dependencies and dashed lines show control dependencies. Select a
  group to inspect a step, or use the layers button to expand the group
  without changing your selection. Drag to pan, scroll to zoom or use
  **Fit graph**.
- **Timeline** shows queue and execution times. **Steps** lets you search
  by name, status, agent or invocation number. **Copy step link** opens
  that invocation directly.
- In **Properties**, use `←` and `→` on the **Run** and **Step** tabs to switch
  between them. To resize the panel, drag its divider or focus the divider
  and use the same arrow keys.
  Double-click or press `Enter` to reset the saved width. On narrow screens,
  tap the panel icon beside the run actions or the selected step below the
  graph or timeline. Press `Esc` to close the panel.
- Failed runs open on the failed step when one is known. The log viewer
  looks for the first recognizable error and otherwise starts at the end.
  Open **All logs** and select **All steps** for combined output.
  Scroll up to pause following; click the unread count to catch up.
- Press `/` in the log viewer to search. Use `Enter` and `Shift+Enter` to
  move between matches. Filter by step, attempt or stream. Copy and download
  include matching lines from the loaded output, including folded repeats.
  Load the full logs before sharing a range. Click a line number and
  Shift-click another in the same step, then choose **Copy link**.
- **Artifacts** lists recorded tree previews for standalone runs. On a
  coordinator you can download exported trees as tar archives with artifact
  access. Matching previews link back to the producing steps.

Large runs show 200 invocations at a time. Use **Go to #**, a dependency
link or a step name in **Developer** or **Steps** to reach another page.
Edges connect visible nodes. The counts on the **Run** tab cover the whole run.

**Cancel** is available while waiting or after an active writer's first
heartbeat. Cancellation is terminal; start a fresh run
with a new ID to try again. Waiting runs show the next wake time and need no
heartbeat. A lost heartbeat marks an active run **Interrupted**. Check its
history before resuming.

The server binds to loopback. `--db` defaults to `runs.db`; `--port 0` selects
a free port. The binary includes the UI, icons and fonts. No Node installation
or internet access is required to use it.

### Read a live estimate

Nebula estimates remaining time automatically from recorded runs. Open a
pipeline or its launch form to see the typical duration. During a run, click
the run status to see the estimated finish and how Nebula calculated it.
**Steps** and the **Step** tab in **Properties** show individual estimates.
A finish time can move as new work appears or a step takes longer than usual.

- Nebula prefers the selected revision. A historical estimate needs three
  independent successes that lasted longer than the time already spent.
  Cache hits and runs waiting for signals don't train the run duration.
  **Slow** means elapsed time exceeds the historical 90th percentile (P90).
- Parallel branches overlap. A timer or retry has a known wake time; an
  external signal has no predicted arrival. **Known work until** covers
  just the work Nebula can currently time. A missing estimate means there
  isn't enough evidence.
- **At risk** compares expected work with the coordinator's current
  execution deadline. A durable wake starts a new timeout. For runs that
  usually finish in one turn, the launch form can suggest a timeout from
  the historical P95 plus 25%. Suggestions never change the selected timeout.
- The pipeline overview compares revision medians and checks how far past
  estimates were from actual durations. Each historical check uses only
  runs already finished when that run started.

On a coordinator, open **Queues** to see projected starts and when current
work may clear. **Agents** shows the next expected slot release. A slot can
go straight to another queued step. These estimates assume no new arrivals
and cover only work already submitted to the scheduler. Pauses, missing
measurements and large backlogs can leave estimates unavailable.

```sh
nebula inspect --db runs.db --id build-01   # Standalone
nebula explain RUN --json                  # Coordinator
```

In JSON, add `forecast.remainingUs` to `forecast.at` for the projected
finish in Unix microseconds. `forecast.queueUs` is the predicted wait
until the next start, separate from time already spent queued. A missing
or zero remaining duration means unknown. The standalone inspector can
use recent local runs even if the dashboard has never been started.

### Report work units

If you know how much work there is, report **absolute counts** from inside
a pipeline. The call is synchronous. The dashboard shows the fraction,
average throughput and a progress bar; it never converts a time estimate
into a measured percentage.

```ts
import { pipeline, step } from "@nebula/sdk"
import { progress } from "@nebula/sdk/telemetry"

const convert = step<string, string>("convert")
export default pipeline("convert-files", async (files: string[]) => {
  const outputs: string[] = []
  for (const file of files) {
    progress({ completed: outputs.length, total: files.length, unit: "files" })
    outputs.push(await convert(file))
  }
  return outputs
})
```

Use safe integers, `0 <= completed <= total` and `total > 0`. The optional
unit starts with an ASCII letter and contains up to 24 letters, digits,
hyphens or underscores. Counts and units are public even with previews
disabled. Updates are coalesced and best effort. Reporting 100% neither
finishes a step nor changes its result.

For progress **within** a step, a Go handler can call
`engine.ReportProgress(ctx, engine.Progress{Completed: 3, Total: 8, Unit: "rows"})`.
Unix host commands can opt in with `exec(name, { progress: true, argv })`.
If `NEBULA_PROGRESS_FD` is set, write `completed total [unit]` followed by
a newline to that descriptor. Containers and commands with secret or
resource files don't receive this channel. See [the complete example](examples/progress.ts):

```sh
nebula run --progress --allow-exec --artifacts ./objects examples/progress.ts
```

## Simulate capacity and failures

Use **Simulations** in the dashboard or `nebula simulate` to compare a
workload against a proposed change. Both run the scheduler against virtual
agents. They never dispatch a step, send a signal, change a real queue or
drain a real machine. To test the behavior of one pipeline with mocked
handlers in a TypeScript test, use `@nebula/sdk/testing` instead.

Try a [synthetic fleet](examples/capacity/workload.json) and a
[maintenance scenario](examples/capacity/study.json) from this repository:

```sh
nebula simulate examples/capacity/study.json --workload examples/capacity/workload.json
```

The one-minute workload has three kernel builds and two GPU testers.
The scenario repeats the minute for half an hour, doubles demand and
drains one tester for five minutes. Compare the candidate with the
unmodified **simulated baseline** over the same period. Check unfinished
runs and queue depth alongside throughput. P95 measures completed runs;
a blocked pipeline can make that number look better.

In this example, all 180 runs finish, but P95 rises from 23 seconds to
126 seconds. A third GPU tester brings P95 back to 23 seconds. Speeding
up compilation has no effect on P95, yet removing the only compiler
stalls every build. The bottleneck and the single point of failure are
different machines.

In `nebula ui` or as a coordinator administrator, open **Simulations**.
Choose the time range, project and pipeline. Start with a scenario preset
or edit the recorded workload directly. **Run simulation** replays history
in virtual time without executing pipeline code or changing the live fleet.

**Overview** shows playback and calibration. Inspect a point on the timeline
or an individual event, then open **Bottlenecks** to rank steps by execution,
queue or critical-path time. **What-if** compares traffic sweeps, sensitivity
and losing individual agents. **Try change** loads the measured adjustment
into the editor; rerun to compare it to the last candidate. **Resilience**
shows fault recovery and how often the trials met your expectations.

Save named drafts in this browser tab. They contain overrides only and
apply to the selected history window. History keeps the latest trace and
eight earlier summaries; compare candidates of equal duration. Open
**Simulated configuration** to download the scenario and recapture its
window for the CLI. Runs that finish later can change that capture.

### Capture and calibrate

```sh
# Coordinator: opt into recording fleet and admission metadata.
nebula serve --listen 127.0.0.1:7331 --db builds.db --record-simulation

# After running work, export from the active coordinator as an administrator.
nebula simulate capture --server http://127.0.0.1:7331 --since 7d --out week.json

# Or use an existing local journal. No coordinator is needed.
nebula simulate capture --db builds.db --since 24h --out day.json
nebula simulate --workload day.json
```

A capture is a portable JSON workload. It contains timings, step names,
scheduling constraints and fleet metadata. It excludes handler inputs,
outputs, logs, original run IDs and credentials. Concurrency keys are
replaced by group numbers. Treat machine and project names, labels
and other scheduling metadata as internal information. `--out` creates
a new private file. Without `--out`, capture writes to stdout.

Recording is optional. While enabled, the coordinator keeps 30 days of
admissions and topology changes plus the last earlier fleet state.
Changes between flushes (normally 250 ms apart) can collapse into one.
Without samples, Nebula estimates capacity from agents, requirements
and overlapping executions visible in the selected runs. It cannot
infer idle machines or unused capacity.

Use `--project` and `--pipeline` to narrow history. Excluding competing
work can make capacity look more available than it was. Capture uses the
same terminal-run index as Insights. The server indexes asynchronously;
the local CLI catches up before reading. Rejections are demand evidence,
not executable graphs. Review warnings about missing data and inferred
capacity. Before changing the fleet, compare observed and simulated
throughput and latency. A close baseline fit is a sanity check; test the
prediction separately against a real change.

### Run a scenario

Save this as `monday.json`, replacing the pipeline and agent names with
ones from your workload:

```json
{
  "name": "Monday morning",
  "seed": 42,
  "workload": { "kernel/ci": { "frequency": 2 } },
  "faults": [
    { "at": "1h", "type": "disconnect", "agent": "builder-03", "duration": "30m" },
    { "at": "1h15m", "type": "latency", "storage": "s3", "multiplier": 5, "duration": "15m" }
  ],
  "expectations": { "p95Duration": "<30m", "maxBacklog": 100, "maxUnfinished": 0, "indeterminateRuns": 0 }
}
```

```sh
nebula simulate monday.json --workload day.json
nebula simulate monday.json --workload day.json --iterations 100 --seed 42 --json > report.json
```

The report is written even when an expectation fails and the command
exits unsuccessfully. `--trace 5000 --json` includes a bounded playback
trace. Keep the scenario, captured workload, CLI version and seed together
to reproduce a result. A new capture of a relative time window selects
different runs. The first iteration is the reported candidate. Later
iterations use successive seeds for fault draws and resample recorded
runs within each pipeline, preserving whole graphs and arrival times.
Any iteration that misses a threshold fails the command. Throughput
counts all completions per hour, including failures. Set `failedRuns`,
`indeterminateRuns` and `maxUnfinished` to zero to require all runs to pass.

### What changes in a study?

Workload times ending in `Us` are microseconds relative to the window
(`fromUs` is its Unix origin). A step's `after` entries are one-based
indices in that run. `transferUs` is part of `durationUs`. Scenario
times use duration strings such as `20s`, `15m` or `2h30m`. See the
[typed fields](sdk/simulation.ts) and [workload format](internal/simulation/model.go).

| Question | Scenario fields |
| --- | --- |
| What if a trigger fires more often? | `frequency` multiplies all traffic; `workload` applies a further multiplier by pipeline. A longer `duration` repeats the captured window, including quiet periods. `sweep` tries alternative global multipliers. |
| What if we lose a builder? | `remove` takes agent IDs. `nMinusOne` tests removing each candidate agent separately. `add` supplies new agent profiles; `fleet` changes a pool's replica count, slots or capacity. Placement constraints still apply. |
| Which improvement helps most? | `sensitivity` separately cuts each step's duration by 20% and adds one agent to each pool. `steps` accepts a step name or `project/pipeline/step`. `transferSpeed: 2` halves measured transfer time. |
| Can we catch up after an outage? | Supply `faults` with window-relative `at` and optional `duration` (default: through the end). `recoveryTime` measures from the first fault until service returns and the ready queue falls to its pre-fault size. |

To retry a failed upload after one second, use
`steps: { upload: { retry: { attempts: 2, delayMs: 1000 } } }`.
Omitting `maxDelayMs` uses the SDK ceiling of 36,500 days. An explicit
`maxDelayMs: 0` requests immediate retries. An override replaces the
recorded policy and its measured backoff for that study.

For a changing fleet, use `fleet: { build: { extraReplicas: 1 } }` to add
one agent in each snapshot where the pool is present, or `replicas` to
set a fixed size. Both use the existing profiles in agent ID order.

`drain` stops new placements. A `disconnect` allows in-flight work to
continue for 15 seconds and receipts to reconcile for 30 seconds. A
`crash` loses active attempts immediately. Unknown outcomes become
indeterminate unless the step allows one recovery repeat. A lost
mutable workspace cannot be recreated. A coordinator or database
`outage` pauses grants and result commits; it does not simulate the
database internals or measure actual failover time.

`failure`, `timeout` and `latency` apply at attempt start. Ordinary
failures can retry; timeouts cannot. `storage` selects the measured
transfer portion, without distinguishing individual buckets.
`burst` changes arrivals in the interval. `probability` is drawn per
matching attempt for command faults and once per event for fleet,
service and traffic faults.

The interactive API accepts a JSON scenario via `POST /api/simulations`
with `X-Nebula-Action: schedule` and the same query filters as capture.
It admits one request at a time, with a 30-second budget, 1 MiB request
body, 100 iterations, 24 sweep points and a 10,000-event playback limit.
Use the CLI for larger studies.

### Exercise a different TypeScript branch

Trace simulation reuses the recorded branch. If a failed request could
change the workflow, run a local TypeScript pipeline with explicit mocks:

```sh
cd examples/simulation
nebula simulate scenario.ts --workload workload.json \
  --flow pipeline.ts --fixtures fixtures.json
```

Here, a failed cache check retries before the TypeScript `catch` runs.
The pipeline then waits one virtual second and requests a rebuild.
Each arrival gets a fresh VM and the same fixture input. For each
requested step, `steps` in [fixtures.json](examples/simulation/fixtures.json)
provides a required `duration`, optional `transfer` included in that
duration, and JSON `output` (default `null`). The step name takes
precedence over the handler name. The workload sets queue and priority.
This mode supports up to 256 simultaneous flows and simulates timers and
step placement. It rejects child runs, external signals, environment
resolution and run-level concurrency groups. Historical replay treats
signal and child waits as fixed delays; captured children run independently.
It cannot predict a different parent branch or run-group admission order.

A [typed scenario](examples/simulation/scenario.ts) imports
`scenario` from `@nebula/sdk/simulation` and default-exports the data.
Local scenario modules can import relative helpers. Node APIs, application
handlers, wall-clock time and `Math.random` are unavailable. The dashboard
and coordinator accept JSON scenarios only.

## Inspect performance and telemetry

Open **Insights** in the standalone dashboard or as a coordinator administrator.
**Overview** starts with findings from the last seven days. Pick a project,
pipeline or time range. Open a finding to inspect its evidence and the steps
that changed. **Previous period** compares metrics with the preceding
interval of the same length. Findings use the runs in the selected range.

Select a metric to explore its trend. Click an interval to filter the
report. Choose **Inspect interval** for its runs or **Clear interval**
to restore the full range. Drag to zoom. With a chart focused, use arrows
to explore, Shift + arrows to select and Enter to filter or zoom.

**Performance** keeps the same scope and interval. Search and sort pipelines
or steps by timing, reliability, efficiency or resource use. Open a row to
inspect recent examples.

**Compare** can start with representative runs from a finding, or a failure
and the previous successful run. Pick either side of a step difference to inspect its
attempts, measurements and output. **Run analysis** also shows the critical
path, application metrics and structured logs. The URL keeps your selection
and filters so you can share a comparison or return to an investigation.

On a coordinator, administrators can choose **Compare → Revisions** to
compare all completed runs for two revisions of one pipeline in the selected
range. The two most recently run revisions are selected by default. Change
either revision, swap the pair, or choose **Compare latest runs** to inspect
individual attempts. The URL keeps both revision IDs.

**System** shows coordinator history across all projects. Relative ranges
refresh every 15 seconds while visible. A fixed range shows the last recorded
sample. Alerts and recovery counters describe the current coordinator. Use
**Inspect recovered runs** to find completed runs in the selected range that
repeated work after an unknown outcome.

The [bundle budget example](examples/telemetry/budget.ts) needs no handlers,
checkout or process grants:

```sh
go run ./cmd/nebula run --db demo.db --id web-1 examples/telemetry/budget.ts
go run ./cmd/nebula run --db demo.db --id web-2 \
  --input '{"sizeKiB":560}' examples/telemetry/budget.ts
go run ./cmd/nebula insights --db demo.db --since 24h
go run ./cmd/nebula insights --db demo.db web-1
go run ./cmd/nebula compare --db demo.db web-1 web-2
go run ./cmd/nebula ui --db demo.db
```

The CLI returns JSON. `insights` also accepts `--project` and `--pipeline`.
The overview counts terminal runs **started** during the window. It excludes
cancellations from the success-rate denominator and reports nearest-rank
p50/p95/p99. The server indexes completions asynchronously. The CLI catches
up before reporting; individual run analysis and comparison work immediately.
Comparisons match qualified step names and occurrence, even if a revision
renumbered the graph.

The same reports are available over HTTP:

| GET | Parameters |
| --- | --- |
| `/api/insights` | Optional `project`, `pipeline`, `from` and `to`; `explore=1` for Overview and Performance, with optional `previous=1`; `recent=1` or `recent=recovered` for runs only |
| `/api/insights/run` | `id` |
| `/api/insights/previous` | `id`; returns the latest indexed success started strictly earlier in the same project and pipeline, or an empty ID |
| `/api/insights/compare` | `first` (baseline), `second` (candidate) |
| `/api/insights/revisions` | Coordinator administrators: `project` and `pipeline`; optional `from`, `to`, `baseRevision` and `candidateRevision` |
| `/api/insights/system` | Optional `from` and `to`; `intervalUs` gives the grouping interval for chart samples |
| `/api/logs` | `id`, `invocation` and `attempt` for a bounded output excerpt; requires log access |
| `/api/simulations` | Same filters as Insights; `capture=1` exports the workload |

Time ranges use Unix microseconds, inclusive start and exclusive end,
defaulting to the last 24 hours for HTTP requests. The maximum range is 366 days. The overview
lists up to 20 recent runs, 20 busiest pipelines and 20 steps with the most
total execution time. `explore=1` raises each limit to 100 and groups steps by
project, pipeline and qualified name. Step percentiles count measured calls;
each sparkline point summarizes one run, including repeated calls.

Revision comparisons list up to 100 recent revisions plus any older selected
revisions with runs in the range. They show median execution per timed call
for up to 100 steps ranked by total execution across both revisions.

Run duration is elapsed time, including durable sleeps. Execution and queue
times are sums across physical attempts, so parallel work can exceed wall time.
The highlighted dependency path maximizes measured execution time; queue
contention, timers and retry delays aren't dependency edges.

First-pass success counts passes without a retry among passed and failed
runs or calls. Cache hit rate uses only recorded hits and misses. P95
queue-only time measures the time per run when work was queued and no
step was executing. For steps, P95 queue uses the summed wait per measured
call. Critical path frequency is the share of timed calls on the highlighted
path. Retry time counts execution spent on attempts followed
by a retry, excluding recovery and preemption. Some metrics are unavailable
for runs indexed by older versions.

Overview ranks up to 20 findings across the selected pipelines. Two or more
failures in the latest ten non-canceled runs trigger a finding. Other
findings compare the latest five successful runs with the previous five
within the selection, independently of the preceding-period toggle:

- Median duration rose or fell by at least 30% and 100 ms.
- Retries rose by at least 50% and two retries, affecting multiple runs.
- Median queue time rose by at least 50% and five seconds.
- A step's median peak memory reached 90% of requested memory and rose by at
  least ten percentage points. For repeated calls, each run contributes the
  highest measured peak-to-request ratio. The request is a scheduling
  reservation, not a memory limit.

For `exec` and `workspace.exec`, compare measured CPU time, peak resident
memory and storage I/O with requested resources. A run's peak is the **largest
measured attempt peak**, not the sum of overlapping processes. On Linux,
delegated cgroup v2 measurements include the group; fallback accounting uses
the process's wait result and live procfs data for the driver. Unsupported
counters are unavailable. A live sample can miss a short command; its final
measurements still travel with the outcome, including on remote agents.

### Application metrics and logs

```ts
import { counter, gauge, histogram, log } from "@nebula/sdk/telemetry"

const checks = counter("checks", { labels: ["target"] })
const size = gauge("bundle.bytes")
const latency = histogram("request.ms")

// Inside a pipeline:
await checks.inc({ target: "web" })
await size.set(1048576)
await latency.observe(23)
await log.info("Bundle checked", { target: "web", cached: false })
```

`add(n)` accepts a nonnegative counter delta. Gauges and histograms accept
finite numbers. Labels are inferred from the declaration and must be strings.
`log.debug`, `info`, `warn` and `error` take a message and optional flat JSON
fields. Each call creates a lazy handle: awaiting the same handle twice records
one observation. They use no execution slots. `simulate()` returns inspectable
`measurements` and `logs`; see the [tests](sdk/telemetry.test.ts).

**Explicit observations are public run data**, retained with named runs even
without `--previews`. Keep secrets out of messages, labels and fields.
Names and field keys start with an ASCII letter and contain up to 64 letters,
digits, dots, underscores or hyphens. Per run: 256 distinct metric series,
8 labels per series, 4,096 records, 8 KiB per JSON record and 1 MiB total.
Instrument declarations validate immediately; malformed or over-budget
measurements reject on demand. Replay verifies
committed records without emitting them again.

### Coordinator monitoring

```sh
go run ./cmd/nebula serve --project examples/telemetry --db demo.db \
  --metrics --log-json
```

`GET /healthz` returns 204 for a live coordinator. `GET /readyz` returns
204 when history responds and the coordinator isn't draining.
`GET /api/telemetry` returns live JSON; `--metrics` adds Prometheus text
at `GET /metrics`. Insights,
health and monitoring endpoints use the coordinator's administrator access
rules. Set `NEBULA_TOKEN` and use bearer authentication when scraping a
protected coordinator. Runner, agent and source credentials don't grant access.

```promql
sum(rate(nebula_runs_failed_total[5m]))
histogram_quantile(0.95, rate(nebula_step_queue_seconds_bucket[5m]))
nebula_scheduler_blocked{reason="no_agent"}
nebula_sources_pending_bytes
```

The [metric definitions](internal/telemetry/visit.go) list all names and units.
`nebula_steps_attempts_total` counts completed physical attempts, including
failures. A failed attempt followed by a successful retry increments
`nebula_steps_failed_total` and `nebula_steps_passed_logical_total` once each.
`nebula_steps_retries_total` counts scheduled retries; the historical report
counts retries that returned an outcome. A canceled backoff can make these differ.
`nebula_steps_recoveries_total` and the Insights `recoveries` field count
repeats scheduled after an unknown outcome, separately from retries.
`nebula_recovery_refusals_total` counts recovery requests stopped by a missing
or unverifiable outcome. A refusal does not count as another attempt.

The System view flags work with no eligible agent, ready work or pending
deliveries older than five minutes, and uncertain outcomes or telemetry
drops recorded since startup. Open **Infrastructure → Queues** for placement
decisions and live process samples. CPU and memory reservations are scheduling
requests; sampled and final usage measure consumption.

Add `--otlp http://127.0.0.1:4318` to export OTLP/HTTP JSON to a collector
(HTTPS required off loopback). Metrics default to `--otlp-interval 15s`.
Active run segments and attempt spans share a trace ID across restarts;
direct launches and shared-source receipts can link an incoming W3C
`traceparent`. Trigger deliveries link the receipt to each new run.
`--trace-context` additionally passes `TRACEPARENT` to local and remote
commands, unless the command specifies it explicitly. Structured lifecycle
logs accompany the spans. These include run and agent identifiers, not
command lines, step payloads, application logs or process output. Export is
asynchronous and best-effort: check `nebula_telemetry_dropped_total` for
queue overflow, failed batches and sampling failures.

Operational counters reset on coordinator restart. By default, exporters
only receive system metrics. `--export-app-metrics` explicitly includes
application names and label values in `nebula_app_counter_total`,
`nebula_app_gauge` and `nebula_app_histogram` (label `name` and prefixed
`tag_` keys). These aggregate across runs on this coordinator, capped at 256
series; use distinct names for distinct units. In label keys, `_` becomes
`__`, `.` becomes `_d` and `-` becomes `_h`. Overflow affects only export.
No external service is contacted unless configured.

The coordinator retains system gauge averages in the database at 5-second
resolution for 6 hours, then 1-minute for 7 days, hourly for 90 days and
daily for a year. `nebula ui` can read these samples without a coordinator.
Execution summaries and recorded observations follow run history.

## Build and test a C program

With `make` and `cc` on your `PATH`, run the [build example](examples/build.ts):

```sh
go run ./cmd/nebula run --allow-exec --source examples/hello \
  --artifacts ./objects --jobs 2 examples/build.ts
```

The [build helper](examples/compile.ts) uses `exec` from `@nebula/sdk/build`:

```ts
const binary = exec(`build-${mode}`, {
  input: tree,
  argv: ["make", `MODE=${mode}`],
  outputs: ["bin/hello"],
  cache: { tools: ["cc"] },
})
await exec(`check-${mode}`, { input: binary, argv: ["./bin/hello", mode] })
```

Both builds consume one snapshot of [the source directory](examples/hello/Makefile).
Each can write `config.h` and `bin/hello` without touching the checkout or the
other build. Each check executes the binary in a fresh workspace and verifies
its mode. Process output goes to stderr. Stdout contains two small
artifact references named `debug` and `release`.

To try the release binary, substitute its `sha256:…` digest and choose a new
destination directory:

```sh
go run ./cmd/nebula export --artifacts ./objects sha256:… ./release
./release/bin/hello release
```

- `--source DIR` grants `snapshot()` access to one tree. Put the artifact store
  and any SQLite database outside it. Snapshots support regular files and
  directories, including executable files and empty directories.
- `--allow-exec` enables host commands **for trusted pipelines and sources**.
  A workspace is a private working copy, not an OS sandbox. Arguments are passed
  literally. The process gets `PATH`, private `HOME` and `TMPDIR` directories,
  and any variables declared in `env`.
- `exec` starts in an empty workspace when `input` is omitted. Declare relative
  `outputs` to capture files or directories as one tree. Omit `outputs` for a
  check with no artifact. A nonzero exit or missing output fails the step.
- `--artifacts DIR` is required for either grant. Use `--timeout 30m` for long
  builds; the default run timeout is 30 seconds.

## Pin a toolchain

Define an environment in the pipeline or import it like any other TypeScript
value. For example, this build needs `make` and a compiler in the image only:

```ts
import { environment, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"

const builder = environment("builder", { image: "gcc:15" })

export default pipeline("release", () =>
  exec("compile", {
    environment: builder,
    input: snapshot(),
    argv: ["make", "MODE=release"],
    outputs: ["bin/hello"],
  })
)
```

`network` defaults to `"none"`. Use `network: "bridge"` to request access
and grant `--allow-container-network` on the coordinator and eligible workers,
or on the standalone run. Pulling an image uses the operator's registry
configuration, independently of the command's network.

The [isolated example](examples/isolated.ts) shares one source snapshot
between debug and release builds. It passes `{ environment: builder }` as
the third argument to `workspace`. Every operation, including `ws.snapshot`,
stays on the same worker with the same pin. Each command gets a fresh
container; only the private `/workspace` directory persists between commands.

```sh
npm run build:cli -- -o /tmp/nebula
/tmp/nebula env list examples/isolated.ts
/tmp/nebula env inspect builder examples/environments.ts
/tmp/nebula env check --container-runtime docker examples/isolated.ts
/tmp/nebula run --container-runtime docker --source examples/hello \
  --artifacts ./objects --db runs.db --id isolated-1 examples/isolated.ts
/tmp/nebula inspect --db runs.db --id isolated-1
```

- `list` and `inspect` evaluate module-level declarations without calling
  the pipeline. The optional entry defaults to `environments.ts`. `check`
  also resolves images and pulls missing layers locally without starting a
  container. Environments created inside the pipeline appear at run time.
- A tag resolves once per name per run. Nebula prefers a matching installed
  image with a repository digest, then registry metadata on a miss. Publish
  local-only images first. To keep the toolchain fixed **across runs**, use
  `repository@sha256:…` as in [environments.ts](examples/environments.ts).
  `requires.arch` selects the target architecture on first use; it defaults
  to the coordinator's architecture, or the local machine's for standalone
  runs. Use a distinct name for each platform or image.
- `inspect` and the dashboard show the request, resolved digest, network,
  platform, worker and any override. Retries, recovery and resumed work
  reuse the pin. Completed replay verifies artifacts without invoking the CLI.
- Use a Linux worker with a local Docker or Podman runtime and the
  corresponding `--container-runtime docker` or `--container-runtime podman`.
  The runtime sees a private writable working copy, read-only root, temporary
  `/tmp`, a non-root user, dropped capabilities and no new privileges.
  The toolchain must work with a numeric user and a literal `argv`; Nebula
  clears the image entrypoint. `env` keys must be identifiers and values
  single-line strings. Container builds bypass the host tool cache.
- CPU is capped at the requested amount (the minimum for elastic requests,
  default one core); an explicit memory request also sets a runtime limit.
  Disk is an admission reservation. Use trusted pipelines, images and workers:
  isolation applies to the command, and the runtime and kernel are shared.

**Run the same pipeline on your host** with a local `make` and `cc`:

```sh
/tmp/nebula run --allow-exec --environment builder=host \
  --source examples/hello --artifacts ./objects examples/isolated.ts
```

Host and container permissions are independent. `--allow-exec` alone does
not replace an image. Repeat `--environment NAME=host` for each intentional
override. The host command has the worker's permissions and network access.

**Test without a runtime** by substituting the environment in one simulation:

```ts
import { exec } from "@nebula/sdk/build"
import { local, mock, simulate } from "@nebula/sdk/testing"
import { builder } from "./environments.ts"

const task = exec("check", { environment: builder, argv: ["cc", "--version"] })
const result = await simulate(task, {
  environments: [builder.replaceWith(local())],
  overrides: [mock(exec, undefined)],
})
const [call] = result.calls(exec)
// call.requestedEnvironment?.name === "builder"
// call.effectiveEnvironment === local()
```

`replaceWith` also accepts another declared environment. The command still
uses the mock; neither target launches a process. Mocks receive both
environments in the final `info` argument, separate from the command input.

## Keep intermediate files between commands

Use `workspace(tree, async ws => …)` when several commands need to read and
modify the same files. For example, build and run the C program in one working
directory, then keep just the executable:

```ts
import { pipeline } from "@nebula/sdk"
import { snapshot, workspace } from "@nebula/sdk/build"

export default pipeline("checked-binary", () =>
  workspace(snapshot(), async ws => {
    await ws.exec("build", ["make", "MODE=release"])
    await ws.exec("check", ["./bin/hello", "release"])
    return ws.snapshot(["bin/hello"])
  })
)
```

`snapshot()` reads the checkout granted by `--source`. `ws.snapshot(paths)`
captures the selected files **inside the working directory**. In the example,
the check sees the binary produced by `make` without an intermediate archive.
The generated `config.h` and object file are discarded when the scope ends.

Each `ws.exec` is a separate step with its own logs, timing and outcome.
Await operations in order: overlapping operations on the same workspace
fail. Keep `ws` and its tasks inside the callback. Return a snapshot to pass
files to another stage. Use standalone `exec` for cacheable commands.

The [multi-stage example](examples/workspace.ts) passes one input task to
two workspaces. Debug and release each configure, compile, link and check in
their own writable copy. Only the source and two final binaries are stored:

```sh
go run ./cmd/nebula run --allow-exec --source examples/hello \
  --artifacts ./objects --jobs 2 examples/workspace.ts
```

The runner creates a working copy on the first operation and removes it
on success, failure or cancellation. If a crash loses a live working copy,
`resume` stops before dispatching more work. Start a new run with a fresh ID.
A completed scope replays from recorded results without running commands.
Finish the scope and return a snapshot before a durable wait. Nebula rejects
suspension with a live working directory.

## Reuse unchanged builds

Run [examples/build.ts](examples/build.ts) twice with the same store. On
the second run, both compilations report `cache hit` on stderr. The two
executable checks still run.
This works with or without SQLite.

Caching is **opt-in per output-producing command**. Use `cache: {}` when the
command and declared inputs fully determine its outputs. Nebula fingerprints
the program in `argv[0]` automatically. Here `make` also calls `cc`, so the
example declares `tools: ["cc"]`. Use `cache.version` to pin other dependencies
such as an external SDK or system header set. Leave `cache` off for side effects
or inputs you cannot pin.

- Changing the input tree, arguments, declared environment, outputs, tools or
  version invalidates the affected build. Touching a file without changing
  its contents or executable bit does not. Reuse is scoped to the pipeline
  directory and artifact store.
- `--no-cache` runs new commands without reading or updating the cache index.
  Remove `objects/cache` to discard the example's index while keeping artifacts.
- For named runs, `inspect` includes the cache key and `hit`, `miss` or `bypass`
  decision, with a reason for misses and bypasses. Use a fresh ID for a new
  build. `resume` uses recorded results regardless of the current cache.

## Record, inspect and resume

Give a run a unique ID and a SQLite file. A named `run` can create the
database. `inspect`, `resume`, `rerun`, local `signal`, `insights` and
`compare` require an existing file:

```sh
go run ./cmd/nebula run --db runs.db --id first --file README.md examples/manifest.ts
go run ./cmd/nebula inspect --db runs.db --id first
go run ./cmd/nebula resume --db runs.db --id first --file README.md examples/manifest.ts
```

`inspect` prints a JSON trace with step outcomes, attempts, timings, errors and
dependencies. Timestamps are Unix microseconds; `queueUs` and `durationUs` are
microseconds. Here, `sha256` and `lineCount` both consume the result of `readText`;
`log` waits for their `all` join.

`resume` reruns the control flow with recorded results. On a completed run it
returns the original result without reading the granted file or logging again.
Supply the same pipeline, JSON input, grants and artifact store. The fingerprint
covers the compiled bundle, including imported helpers. Changing executable
code in a local helper can invalidate replay. A different CLI build can
also change the embedded SDK and therefore the digest. Keep the original
binary for pending workflows and verify replay before upgrading, even if
`version --json` is unchanged. Named standalone runs save
the reachable module graph and input in a private, checksummed start
checkpoint. `resume` uses those exact versions even after `node_modules`
changes or disappears; it still reads the local pipeline and its local
helpers. Operator-installed handlers are pinned separately. Supply the
original [extension bundles](examples/extensions/README.md#run-on-a-worker)
and [binding contracts](examples/providers/README.md#rotation-recovery-and-trust)
even for a completed run. Replaying a completed step does not fetch its
credentials. Resume also verifies recorded artifacts
and stops if one is missing or corrupt.

Independent branches can advance as soon as their inputs are ready and a
worker is available. For example, the debug check in [build.ts](examples/build.ts)
can start while the release build is still running. The final `all` waits for
both checks.

Nebula saves outcomes in the order it delivers them to the pipeline. `resume`
replays that order, even if a later request finished first. If a dispatched
step has no recorded outcome after a crash, Nebula checks its
[recovery policy](#recover-an-interrupted-step). Use `inspect` to see the
policy, agent, attempt history and recovery count. A second process cannot
resume a live standalone run or take over a live coordinator.

The coordinator checks interrupted submissions on startup. The dashboard's
**Resume** action can also recover eligible local steps from the saved
submission. Outstanding remote attempts require the startup receipt check.

SQLite stores recovery checkpoints separately from the dashboard's previews.
Keep the database private: it contains source snapshots, run inputs, resolved
step arguments, results, error details and logs. `--previews` opts into
showing small inputs, outputs and failure messages (up to 16 KiB each),
including command arguments. Logs remain visible without previews. Each
execution captures up to 1 MiB or 8,192 log writes, whichever comes first. A local terminal still
receives all output; remote log streaming is best effort.

Omit `--db` and `--id` for an in-memory run. Use `--jobs N` to cap simultaneous
handlers or `--jobs 1` for serial execution.

### Rerun a pipeline

`rerun` starts a new attempt from a finished root run. Each attempt has its
own ID, history and signal inbox. Pick any retained attempt as the source;
the dashboard's **Attempt** menu switches between them. The pipeline needs
no extra TypeScript options.

Using `first` from [the example above](#record-inspect-and-resume):

```sh
nebula rerun first --file README.md --steps 3 --dry-run
nebula rerun first --file README.md --steps 3 --id check-digest
nebula rerun first --file README.md --steps 3,4 --only
nebula rerun first --file README.md
```

`--db` defaults to `runs.db`. Supply the original host grants, including
the same artifact store if used. Nebula loads the recorded code, inputs
and limits. Omit `--id` to generate a new ID.

| Action | CLI | What runs |
| --- | --- | --- |
| Rerun all | `nebula rerun ID` | Every step the new execution reaches |
| Rerun failed | `nebula rerun ID --failed` | Steps whose final attempt failed, plus downstream work |
| Rerun selected | `nebula rerun ID --steps 3,4` | The chosen invocation IDs and their downstream work |

Find IDs in `inspect` or the step inspector. **Rerun from here** selects
one step. Downstream includes both data dependencies and control flow such
as an `await`. In the example, selecting `sha256` (#3) reuses `readText` and
`lineCount` and runs the final `log` again. Select `readText` (#2) to read
the file afresh. Steps that run can repeat external effects.

`--dry-run` prints a JSON plan with a reason for each `run`, `reuse` or
`skip` decision. The plan describes the source graph. The new execution
can take a different branch or reach steps the source never requested.
Nebula verifies reusable results and artifacts, checks commands against
the new execution and marks inherited steps **Reused** with a link to the
source. They use no worker slot. Timers, signals, child runs and mutable
workspaces start fresh. Unknown execution outcomes block selective reruns.

Clear **Include downstream steps** or add `--only` to run an **isolated
diagnostic**. Each selected step receives its own recorded arguments, even
when another selected step produced them. These are real executions with
normal scheduling and retries. They do not continue the pipeline, fire
completion triggers or count toward pipeline success rates. They remain
visible in global history and by run ID, and leave the pipeline's latest
launch and recent results unchanged. Steps without a recorded command and
mutable workspace operations cannot run in isolation.

For coordinator runs, administrators can use the dashboard or
`nebula rerun ID --remote --failed [--server URL]`. Current access and
pipeline settings must permit a launch. `POST /api/rerun` accepts
`{"source":"ID","mode":"selected","steps":[3,4],"dryRun":true}`.
Modes are `all`, `failed` and `selected`; only `selected` takes `steps`
and optional `only`. Omit `dryRun` to launch, optionally supplying `id`.
`GET /api/attempts?id=ID` lists the visible attempts in chronological order.

## Manage storage

Start with a report and a preview. Run maintenance on the machine that owns
the database. `--db` defaults to `runs.db`; omit `--artifacts` for database-only
operations.

```sh
nebula storage --db runs.db --artifacts objects
nebula pin --db runs.db first
nebula prune --db runs.db --older-than 90d
nebula prune --db runs.db --older-than 90d --apply
nebula unpin --db runs.db first
```

`storage` and `prune` accept `--json`. The dashboard's **Storage** page and
`GET /api/storage` provide the same read-only report on demand. On a
coordinator, use administrator access. For a standalone dashboard, pass
`--artifacts objects` and optionally `--config policy.json` to `nebula ui`.

**Storage** opens on **By pipeline**. Choose **By category** to inspect
retention and reclaimable space. In **Simulate cleanup**, edit a copy of the
retention rules and choose **Preview cleanup**. The report shows eligible
records, reusable database space and removable files separately. The preview never saves
the rules or applies a prune. Copy the generated `policy.json` and dry-run
command to repeat the check on the host, adjusting the database and
artifact paths to match the instance. Open **Pinned runs** to inspect
the first 100 pinned IDs and follow a link to run history.

`POST /api/storage/plan` takes the retention object itself, for example
`{"runs":"90d","logs":"14d","keepLast":20}`, with
`X-Nebula-Action: schedule`. Omitted rules are off for this preview.
The response contains the storage `report` and the prune `summary`
with `applied: false`. Reports and previews share a single scan slot;
a concurrent scan returns HTTP 429. Use the CLI for long scans or
offline PostgreSQL object cleanup.

The database and write-ahead log (WAL) sizes are file sizes. Categories
measure logical payloads and exclude SQLite indexes and row overhead.
Reclaimable bytes estimate what the supplied rules can remove now. The
pipeline ranking shows up to 100 groups by database payload; shared files
are counted once in the store. Deleting rows frees pages for reuse and
usually leaves the database file the same size.

On first open, SQLite builds the recent-launch index for existing catalog
memberships. Allow extra startup time and free space for this write. In the
[150,000-launch benchmark](benchmarks/scale.md#history-and-inspection) the
index added about 12 MB. The cost depends on ID and pipeline name lengths.

### Set a retention policy

Automatic cleanup is **off by default**. Configure it under **Administration
→ Settings**, in a declaration, or seed `retention` in the JSON file
passed to `serve --config` on first startup. Cleanup runs at startup and
then hourly. With `--listen` or `--project`, the coordinator uses its
saved policy. Plain `serve` can apply an enabled file policy only to
unmanaged SQLite history while it holds exclusive coordinator ownership.
It refuses that policy on managed history. Omit `retention` to wake
standalone runs with automatic cleanup disabled.

Offline `storage` and `prune` use their own explicit configuration.
For example, save this as `policy.json`:

```json
{
  "retention": {
    "runs": "90d",
    "keepLast": 20,
    "logs": "14d",
    "previews": "7d",
    "revisions": "45d",
    "unusedArtifacts": "7d"
  }
}
```

```sh
nebula storage --db runs.db --config policy.json --artifacts objects
nebula prune --db runs.db --config policy.json --artifacts objects
nebula prune --db runs.db --config policy.json --artifacts objects --apply
```

Each omitted duration disables its rule. Use whole days (`30d`) or a Go
duration of at least one second (`36h`, `15m`). `--older-than` overrides
only `runs`. `prune` previews by default; `--apply` requires a duration.

- Run, log and preview ages start at completion. `keepLast` saves the newest
  terminal root runs per project and pipeline, with one group for uncataloged runs.
  Retention treats each tree as a unit. Pinning any member protects the tree.
  Their logs and previews can still expire. **Pin** a run to keep all its data.
- Active, waiting, recoverable and indeterminate runs are protected. An active
  rerun also protects its source. Finished attempts can expire independently. A retained
  run keeps its private checkpoints for replay. A retired run loses its entire
  history, including logs, previews and analytics; its ID stays reserved.
- Current revisions, revisions used by retained runs, explicit trigger pins
  and pending or replayable deliveries stay available. [Delivery retention](#delivery-history-and-retention)
  has its own setting.
- `unusedArtifacts` uses file modification time. It covers unreferenced
  archives, stale cache entries and recognized temporary files and workspaces.
  Fresh cache entries protect their outputs. Put artifacts you need in a
  named run and pin it, or export them. A digest kept only outside Nebula
  does not protect a file.

File collection requires a dedicated, Nebula-owned store and Unix directory
locking. Shared, agent and unrecognized stores are protected. A busy store,
an outstanding submission or a new reference can defer collection. Each pass
checks files, then revisions, then runs. A later pass collects dependencies
released by the previous one. After interruption, rerun the same command.

### Check, back up and restore

```sh
nebula doctor --db runs.db
nebula verify --db runs.db --artifacts objects
nebula backup --db runs.db --artifacts objects release.nebula
nebula restore --db restored.db --artifacts restored-objects release.nebula
nebula verify --db restored.db --artifacts restored-objects
```

`doctor` runs SQLite's quick check. `verify` also checks SQLite integrity,
journal ordering, checkpoints, pending signal data, wakeups and catalog
revisions. With `--artifacts` it checks recorded build outputs and hashes
every archive.
To return free pages to the filesystem, run `nebula compact --db runs.db`
during a quiet period. SQLite needs additional disk space and the writer
while it rebuilds the file.

`backup` creates one private, checksummed file from a live SQLite snapshot
and, if requested, the immutable archives in the store. Include `--artifacts`
on both commands for builds. Cache entries, workspaces, agent state, grants
and external services are outside the backup. Protect it like the database;
checksums detect corruption, not tampering.

Restore into **new paths** with existing parent directories. Keep the database,
store and backup separate, without symlinks. Publishing files requires
hard-link support. Restore verifies the staged data and publishes the database
last; an interruption may leave an unused artifact directory. The example
uses new paths for inspection. To resume, stop the old instance and restore
with the same build and original grants, including absolute source and
artifact paths. A snapshot cannot undo external effects performed after it
was taken.

## Develop the dashboard

The [Solid.js 2 and Zag source](web/src/main.tsx) builds into
`internal/dashboard/dist`. Git ignores this directory. Commit frontend
sources and lockfile changes. The [CLI build](#build-from-source) regenerates
the dashboard and refreshes dependencies when the web manifests change.
Use named imports from `@lucide/solid` for all dashboard icons. The build
bundles the icons locally so the dashboard works offline.

```sh
npm run build:dashboard
npm test --prefix web
```

For live frontend edits, start `nebula ui` or
`nebula serve --project examples/catalog` on its default port and run
`npm run dev --prefix web`.
The development server proxies `/api` and `/auth` to `127.0.0.1:7331`.
