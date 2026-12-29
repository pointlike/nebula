# Nebula Playground

[Five-minute walkthrough](../../docs/getting-started/playground.md) · [Dashboard guide](../../docs/guides/dashboard.md)

Run a small online shop on a local coordinator. Checkout tests pass a
package between workers, media jobs compete for an encoder, and a release
waits for a decision. Every run in the dashboard comes from a launch, a
clock, a completion trigger or an incoming event.

From the repository root on Linux:

```sh
cd examples/playground
./start.sh
```

Open <http://127.0.0.1:7331> and sign in as `admin` with the password
printed in the terminal. Use a second terminal in **this directory** for
the rest of the commands. For a short session, start instead with:

```sh
./start.sh --profile quick --port 0 --duration 5m
```

Use the printed URL for port `0`. The launcher builds the dashboard and CLI
from the current checkout and starts separate authenticated worker processes.
It needs Go 1.26+, Node.js 22.18+, npm, `/proc`, `sh`, `grep`
and GNU coreutils (including `timeout`, fractional `sleep` and `sha256sum`).
The first build installs dashboard dependencies automatically. Once Go
modules and npm packages are cached it can run offline. No containers or
external accounts are needed. The example grants **host execution**:
use a trusted checkout. All shop data and credentials are disposable.

## Follow one run at a time

Start with `./start.sh --quiet` for an empty first session. If the
Playground is already running, use `./scenario.sh quiet` in a second
terminal. It pauses the example's timers and completion triggers. Queued
and running work can finish. You keep your accounts and run history.

Open **Pipelines → storefront → checks → Run pipeline**. Keep the
defaults and click **Run pipeline**. Watch the package and catalog
checks run in parallel, then follow the four pricing tests into the
report. On the standard profile this takes about 20 seconds.

You can also launch a single pipeline and open its printed run link:

```sh
./scenario.sh run storefront/checks
./scenario.sh run analytics/transform '{"partitions":4}'
./scenario.sh run storefront/deploy   # waits for your approval
```

To see the difference between **Queued** and **Running**, launch
`media/transcode` twice with one media worker. Open the second run.
It waits for capacity until the first finishes or you add a worker
with `./scale.sh media 2`. Watch its queue time stop increasing as
execution begins.

In quiet mode, `storefront/build` finishes without starting `staging`,
and `media/transcode` finishes without starting `publish`. The explicit
`./scenario.sh alert` event still works. Pauses survive a restart.
Use **Triggers** to resume individual rules, or `./scenario.sh resume`
to restore the rules quiet mode paused. It respects separate dashboard
edits. The tour below assumes automatic runs are enabled.

## Twenty-minute tour

### 0–3 minutes · Find the bottleneck

Open **Overview**, then **Agents** and **Queues**. The first
`media/transcode` is already using `media-01`. The next one arrives at
minute two. Find the waiting `encode-color-loop` attempt and inspect why
the idle build workers cannot take it. They belong to the wrong pool.

One encoder finishes 20 clips per hour, but 30 arrive. At minute three
the first clip completes and triggers `media/publish`. The waiting count
briefly drops; the wait grows again as more clips arrive. A real `exec`
holds the slot with a low-CPU shell command and writes an animated SVG.
An SDK `sleep()` would release the slot.

### 3–6 minutes · Add capacity

Wait for another queued encode, then run:

```sh
./scale.sh media 2
```

Watch `media-02` take work while `media-01` continues. Two encoders can
finish 40 clips per hour. Check **Timeline** on a recent run to compare
queue time with execution time. In quick mode look for the first wait at
12 seconds; each encode takes 18 seconds.

Open a completed `analytics/reports` run. Under **Artifacts**, download
a tar and open `sales.html` locally or inspect `sales.csv`. Compare net
sales with the partition totals from `analytics/transform`. Explore
**Logs**, **App metrics** and **Insights** for the underlying measurements.

### 6–10 minutes · Review a release

Find the waiting `storefront/deploy`. Select the `approval` node,
enter a message ID such as `review-1` and send the JSON string `"approve"`.
Alternatively, paste the run ID or full run URL in place of `RUN` below:

```sh
./scenario.sh approve RUN
./scenario.sh rollback
./scenario.sh approve ROLLBACK_RUN
```

The first rollout moves from 5% to 100%. The second introduces a
one-cent overcharge, fails verification and writes a rollback plan with
0% candidate traffic. The rollback **run** succeeds because it handled
the failed **step**. Inspect the exported `traffic.json` files. These
are routing plans for the demo; they don't change a live website.

Try `./scenario.sh deploy`, then `./scenario.sh reject RUN`. No canary
executes. Reviews are generic signals keyed by version (`v1` by default).
For a custom launch use `./scenario.sh approve RUN v2`. Finish each
review before starting the next: production rollouts share a concurrency
group. A pending review holds no worker slot.

### 10–14 minutes · Trace an incident

```sh
./scenario.sh alert       # authenticated replica.lag event, 45 seconds
./scenario.sh failure     # two orders missing
./scenario.sh timeout     # command deadline, exit 124
./scenario.sh broken-ci   # third pricing shard fails
```

Follow the receipt from **Sources** to the restore drill. It verifies
the backup checksum, rebuilds the order index, retries the busy primary
three times in total and switches to the standby. `./scenario.sh retry`
launches the same drill directly. The timeout uses GNU `timeout` inside
an attempt. In the failed CI run, open the test report: the other shards
finished and their results were exported before the pipeline failed.

### 14–17 minutes · Prioritize and recover work

Pause `ci` under **Queues**, then run:

```sh
./scenario.sh burst       # six pull requests
./scenario.sh hotfix      # critical priority
```

Resume the queue and watch placement across the builders and testers.
For a larger graph, `./scenario.sh large` partitions 1,000 orders into
500 ranges with at most eight rollups in flight.

Try a controlled drain or, while an encoder is busy, an abrupt loss:

```sh
./agent.sh drain media-02
./agent.sh resume media-02
./agent.sh kill media-01
./agent.sh start media-01
```

Draining prevents new assignments. `stop` requests a normal process exit;
`kill` abruptly ends the worker and its active commands. The old session
can appear as draining until its lease expires (about 30 seconds).
A lost encode can repeat
once because it only writes a new file in a fresh command directory.
Check the attempt history. Scaling changes the number of online processes;
it doesn't clear a manual drain.

### 17–20 minutes · Compare alternatives

```sh
./scenario.sh history             # double slots on existing media workers
./scenario.sh history frequency   # twice as many arrivals
./scenario.sh history remove      # remove media-01
./scenario.sh history outage      # crash the media pool for five minutes
```

History uses completed transcodes recorded in the last 15 minutes.
It excludes unfinished work and other pipelines, so compare the observed
sample and simulated baseline before interpreting the candidate. A short
history may include idle time or miss an outage window. In **Simulations**,
try a wider selection and inspect bottlenecks and recovery.

For a reproducible comparison immediately after startup, replace `history`
with `simulate`. The [portable workload](simulations/media.json) repeats
one three-minute encode every two minutes. Over 30 virtual minutes,
`./scenario.sh simulate` compares one encoder (10 completed, five queued)
with two (14 completed, one still running, none queued). Neither simulation
executes commands or alters live schedules, workers or run history.

## Change the workload

| Profile | Online agents | Transcode work / interval | Use it for |
| --- | ---: | --- | --- |
| `standard` | 8 | 180s / 120s | Default tour; one encoder |
| `quick` | 4 | 18s / 12s | Fast feedback; testing shares build, analytics shares general |
| `busy` | 16 | 60s / 30s | Four times the nominal arrival rate; two encoders |
| `chaos` | 8 | 180s / 120s | Busy primary every 35s and missing orders every 65s |

`--seed 42` controls the sales ledger and order counts. Wall-clock
timings, run IDs and passwords vary. `--duration` accepts whole seconds,
minutes or hours, defaults to `30m` and is limited to `2h` after startup.
`./scale.sh POOL COUNT` accepts zero up to the number enrolled in
[profiles.mjs](profiles.mjs). Media has two enrolled workers, four in
busy mode. The `local` agent is part of the coordinator.

| Project | Clock-driven pipelines | Other launches |
| --- | --- | --- |
| [storefront](projects/storefront.ts) | checks, integration, build | staging after build succeeds; deploy by request |
| [media](projects/media.ts) | uploads, thumbnails, transcode | publish after transcode succeeds |
| [analytics](projects/analytics.ts) | ingest, transform, reports, reconcile | Choose 1–1,000 partitions on transform |
| [operations](projects/operations.ts) | health, backup | drill manually or on `replica.lag` ≥ 30s |

The five configured queues are `production`, `ci`, `media`, `analytics`
and `background`. Their weights and run caps are independent of agent
slots. For example, `media/thumbnails` uses the background queue and
general/build workers, leaving the media pool to transcodes.

## Compare permissions

Use a private browser window for a second login. The terminal prints the
initial passwords. Open **Users**, **Teams**, **Permissions** and
**Service accounts** as `admin` to inspect or edit grants.

| Login | Try this |
| --- | --- |
| `admin` | Manage queues, triggers, accounts and execution boundaries. |
| `alice` | Read storefront and launch checks, integration or build. |
| `bob` | Run analytics and download reports. |
| `carol` | View the shop, operate the operations project and drain agents. |
| `dave` | View runs across projects without logs, artifacts or launch rights. |
| `eve` | Launch and review only `storefront/deploy`, without direct worker access. |

The `ci-bot`, `analytics-bot`, `media-worker` and `production-deployer`
service accounts run specific published revisions. Compare the actor and
execution identity on a run. Publishing new code does not transfer a
reviewed revision's delegation to it.

## Stop, restart and reset

```sh
./stop.sh       # or Ctrl+C in the launcher
./start.sh      # reuse the same profile and seed
./reset.sh      # stop the fleet and delete its private state
```

Stopping keeps the database, artifacts, passwords and dashboard edits.
In-flight commands may be interrupted. Restarting restores the profile's
initial worker count and rotates machine credentials. A second launcher
prints the running dashboard URL.
Use `./stop.sh` before starting a replacement. After a reboot, `./start.sh`
automatically clears an abandoned control socket. If worker processes
survived the launcher, it lists their PIDs instead.

When the Nebula build changes, `./start.sh` reloads the saved projects
before timers start. The launcher updates the demo service accounts'
revision pins only when the entry and all its source files still match.
Quiet mode and past runs survive the refresh. If an older run shows
**Pipeline initialization failed** and the coordinator log says
`pipeline digest mismatch`, start a new run from **Pipelines** using the
current revision. Reset only to switch profile or seed, load edits to
the TypeScript examples or start with an empty history.

The ignored `.state/` contains the CLI, staged projects, database,
artifacts, private credentials and bounded process logs. The launcher
uses a private Unix socket for controls. It stages each manifest as
`nebula.ts` with its project and shared helpers inside the publication
root, then uses `nebula publish` after setting up the accounts and grants.
The [source snapshot](source/shop.json) contains only the sample catalog.

From the repository root, `node --test examples/playground.test.ts` runs
the SDK checks. `node --test examples/playground/smoke.test.mjs` starts a
separate temporary fleet on an ephemeral port, tests authorization,
deployment and scale-up, then removes it.
