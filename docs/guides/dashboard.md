# Watch a run in the dashboard

[Documentation](../README.md) · [Projects](projects.md) · [Playground](../getting-started/playground.md)

- **`nebula ui`** opens **Runs** for a local SQLite journal. Watch named
  runs, inspect attempts and request cancellation.
- **`nebula serve --project DIR`** starts a coordinator. Its dashboard
  opens on **Overview**. Follow the [live coordinator workflow](projects.md)
  to launch pipelines, inspect queues and check placement decisions.
  `--listen HOST:PORT` also enables the coordinator. Plain `nebula serve`
  wakes waiting runs without starting an HTTP listener.

![Playground overview with recent runs, a failed test and a pending approval](../images/overview.png)

The [Playground](../getting-started/playground.md) supplies the runs in
these screenshots. Use `Ctrl+B` (`⌘B` on Mac) to collapse the sidebar.
Open **Appearance** in your profile to change the theme or list density.
Press `?` for more shortcuts.

## Watch a local build

Use an [installation](../getting-started/installation.md) with the bundled
dashboard. From the repository root:

```sh
nebula ui --db runs.db
```

Open [127.0.0.1:7331](http://127.0.0.1:7331). `ui` binds to loopback,
defaults to `runs.db` and accepts `--port 0` to pick a free port.

In another terminal in the same directory, run the [C build](../../examples/build.ts)
with `make` and `cc` on your `PATH`:

```sh
nebula run --db runs.db --id build-01 --jobs 2 --previews \
  --allow-exec --allow-read examples/hello --artifacts ./objects examples/build.ts
```

This grants host command execution and records small input and output
previews. Use a fresh ID each time. In **Runs**, search for `build-01` or
the pipeline name. Filter by phase or browse 50 runs at a time with
**Older** and **Newer**. The selected run stays live across pages.

## Find where time went

Open **Timeline** to see queue and execution times. Look for the debug and
release builds running in parallel. Click the status beside the run ID for
overall timing, step counts and the recorded revision.

![In the Playground, four pricing tests run in pairs before the report step](../images/timeline.png)

| View | What to look for |
| --- | --- |
| **Developer** (default) | **Filter steps** searches the list. `J` and `K` move between steps. Selection persists across views until you choose **Follow active step**. |
| **Graph** | Solid lines show data dependencies; dashed lines show control dependencies. Expand groups with the layers button, drag to pan, scroll to zoom or select **Fit graph**. |
| **Steps** | Search by name, status, agent or invocation number. Use **Copy step link** to share an invocation. |
| **Properties** | **Run** shows overall totals. **Step** shows dependencies, timing and resource usage for the selection. |
| **Artifacts** | Follow tree previews to the producing steps. On a coordinator, artifact access also lets you download exported trees as tar archives. |

Large runs show 200 invocations per page. Graph edges connect visible
nodes. Use **Go to #**, a dependency link or a step name in **Developer**
or **Steps** to cross pages.

Use `←` / `→`, `Home` or `End` on view tabs. On narrow screens, open
**More**, tap the step name for the list or use the panel icon for
**Properties**. Drag the divider or use `←` / `→` to resize. Double-click
or press `Enter` to reset. `Esc` closes the panel.

## Investigate a failure

1. Failed runs open on the failed step when known. With log access, you
   see up to 16 KiB from the latest attempt, starting at the first
   recognizable error or the end. Use **Load full logs** for earlier
   output and attempts. For steps without logs, check the output preview
   and execution details.
2. Open **All logs → All steps** for combined output. Filter by step,
   attempt or stream. Scroll up to pause following; click the unread count
   to catch up. Press `/` to search, then `Enter` or `Shift+Enter` to move
   between matches.
3. Copy and download use matching lines from loaded output, including
   folded repeats. Load full logs before sharing a range. Click one line
   number, Shift-click another in the same step, then **Copy link**.

With permission, you can **Cancel** while waiting or after the first
active heartbeat. Cancellation is terminal; retry with a new run ID.
Waiting runs can show a wake time and need no heartbeat. **Interrupted**
means a heartbeat is overdue. Check attempt history and possible side effects
[before resuming](../concepts/durability-and-replay.md).

## Read an estimate

Click the run status for the projected finish and its basis. **Steps** and
**Properties → Step** show individual estimates. Nebula prefers the selected
revision and needs three independent successes longer than the time already
spent for a historical remaining-time estimate. It excludes runs with cache
hits or signal waits from run-duration estimates.

- **Slow** means elapsed time exceeds the historical 90th percentile (P90).
- **Known work until** covers only work Nebula can time. Parallel branches
  overlap, timers and retries have wake times, and signal arrivals are
  unpredictable. New work can move the estimate.
- **At risk** means expected work may exceed the current coordinator
  deadline. A durable wake starts a new timeout. For pipelines that usually
  finish in one turn, the launch form can suggest P95 plus 25%. You choose
  whether to change the timeout.

On a coordinator, the pipeline overview compares revision medians and
checks estimates against actual durations using history available at each
start. **Queues** projects starts and backlog clearance; **Agents** shows
the next expected slot release. Both assume no new arrivals. Pauses, sparse
measurements or large backlogs can prevent a forecast.

```sh
nebula inspect --db runs.db --id build-01   # Local history
nebula explain RUN --json                  # Coordinator run ID
```

For a positive `forecast.remainingUs`, add it to `forecast.at` for the
projected finish in Unix microseconds. A missing or zero duration means
unknown. `forecast.queueUs` predicts additional wait until the next start.

## Show measured progress

Report absolute counts to show a fraction and average throughput.
`progress()` is synchronous; updates are coalesced and best effort.
Only the pipeline determines completion. This example assumes a `convert`
handler:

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

Use safe integers with `0 <= completed <= total` and `total > 0`. The
optional unit starts with an ASCII letter and allows up to 24 ASCII
letters, digits, hyphens or underscores in total. **Counts and units are
public even with previews disabled.**

For progress within a step, a Go handler can call
`engine.ReportProgress(ctx, engine.Progress{Completed: 3, Total: 8, Unit: "rows"})`.
A Unix host command opts in with `exec(name, { progress: true, argv })`.
When `NEBULA_PROGRESS_FD` is set, write `completed total [unit]` followed by
a newline to that descriptor. Containers and commands with secret or
resource files lack this channel.

Try the [complete progress example](../../examples/progress.ts) in a terminal:

```sh
nebula run --progress --allow-exec --artifacts ./objects examples/progress.ts
```

For trends across runs, see [Insights and telemetry](../operations/observability.md).
