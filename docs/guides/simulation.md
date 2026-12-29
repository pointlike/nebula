# Simulate capacity and failures

[Documentation](../README.md) · [Dashboard](dashboard.md) · [Distributed execution](../operations/distributed-execution.md)

`nebula simulate` and **Simulations** in the [dashboard](dashboard.md) run
the scheduler in virtual time with simulated agents. Live queues, agents
and signals stay untouched. To test one pipeline, see
[testing with mocks](testing.md).

## Find a bottleneck

From the repository root, run the [maintenance scenario](../../examples/capacity/study.json)
against the [synthetic fleet](../../examples/capacity/workload.json):

```sh
nebula simulate examples/capacity/study.json --workload examples/capacity/workload.json
```

The workload has three kernel builds per minute, one compiler and two GPU
testers. Both simulations repeat the minute for half an hour. The candidate
doubles demand and drains one tester for five minutes.

| Simulation | Completed | P95 duration | Peak queue |
| --- | ---: | ---: | ---: |
| Unchanged baseline | 90 of 90 | 23 s | 0 |
| Candidate | 180 of 180 | 126 s | 13 |
| Candidate with a third GPU tester | 180 of 180 | 23 s | 2 |
| Candidate without the compiler | 0 of 180 | — | 180 |

The GPU testers limit throughput. Faster compilation leaves P95 unchanged,
but losing the sole compiler blocks every build. **Check unfinished runs
and queue depth alongside P95.** P95 covers only completions, so blocking a
slow pipeline can make latency look better. Throughput counts all completions
per hour, including failures.

## Try a change in the dashboard

Open **Simulations** in `nebula ui` or as a coordinator administrator.
Pick a time range, project and pipeline. Choose a preset or edit the
scenario, then **Run simulation**.

1. In **Overview**, check warnings and compare observed throughput and
   latency with the simulated baseline. Inspect a playback point or event.
2. **Bottlenecks** ranks steps by execution, queue or critical-path time.
   **What-if** tests traffic changes, faster steps and losing agents.
   Choose **Try change** to load an adjustment into the editor and rerun.
3. **Resilience** shows fault recovery and how often trials met expectations.
   Compare candidates of equal duration. History keeps the latest trace
   and eight earlier summaries.

Drafts save only overrides in this browser tab. Use **Simulated configuration**
to download the scenario and recapture its window for the CLI. Later
completions can change that capture.

## Capture a workload

For an existing SQLite journal:

```sh
nebula simulate capture --db builds.db --since 24h --out day.json
nebula simulate --workload day.json
```

To record fleet changes and admissions, start the coordinator with
`--record-simulation`:

```sh
nebula serve --listen 127.0.0.1:7331 --db builds.db --record-simulation
```

After running work, capture as an administrator in another terminal:

```sh
nebula simulate capture --server http://127.0.0.1:7331 --since 7d --out week.json
```

- `--out` creates a new private JSON file; omit it for stdout. Captures
  contain timings, step names, constraints and fleet metadata. They exclude
  handler inputs, outputs, logs, original run IDs and credentials.
  Concurrency keys become group numbers. Keep machine and project names,
  labels and other scheduling metadata internal.
- Recording retains 30 days of admissions and topology changes plus the
  last earlier fleet state. Changes between flushes (normally 250 ms apart)
  can merge. Without samples, Nebula infers capacity from observed agents,
  requirements and overlapping work. Idle machines and spare capacity
  can be invisible.
- `--project` and `--pipeline` narrow history. Excluding competing work
  can overstate capacity. Capture uses the [Insights](../operations/observability.md)
  terminal-run index. The server indexes asynchronously; the local CLI
  catches up first. Rejections show demand but lack runnable graphs.

Calibrate against the original history window, even if the scenario changes
its duration. Check the prediction separately against a real change.

## Set pass criteria

Save this as `monday.json` to test a disconnect and slower transfers
against the synthetic fleet:

```json
{
  "name": "Monday morning",
  "duration": "30m",
  "seed": 42,
  "workload": { "kernel/ci": { "frequency": 2 } },
  "faults": [
    { "at": "3m", "type": "disconnect", "agent": "gpu-b", "duration": "5m" },
    { "at": "3m15s", "type": "latency", "storage": "s3", "multiplier": 5, "duration": "1m" }
  ],
  "expectations": {
    "p95Duration": "<5m", "maxBacklog": 25,
    "maxUnfinished": 0, "failedRuns": 0, "indeterminateRuns": 0
  }
}
```

```sh
nebula simulate monday.json --workload examples/capacity/workload.json
nebula simulate monday.json --workload examples/capacity/workload.json \
  --iterations 100 --seed 42 --json > report.json
```

Setting `failedRuns`, `indeterminateRuns` and `maxUnfinished` to zero
requires every run to pass. The first trial is the reported candidate.
Later trials use successive
seeds and resample whole run graphs within each pipeline, preserving
arrival times. A missed expectation in any trial produces a report and a
nonzero exit code. Add `--trace 5000` with `--json` for bounded playback.
Save the scenario, workload, CLI version and seed to reproduce results.

## Choose scenario fields

In a [workload](../../internal/simulation/model.go), `fromUs` is the Unix
origin and times ending in `Us` use microseconds. `after` lists one-based
step indices within the run. `transferUs` is included in `durationUs`.
[Scenario fields](../../sdk/simulation.ts) use durations such as `20s`,
`15m` and `2h30m`.

- **Traffic:** `frequency` multiplies arrivals globally; `workload` adds a
  per-pipeline multiplier. Longer `duration` repeats the window including
  quiet periods. `sweep` tries global multipliers; `burst` changes traffic
  during an interval.
- **Fleet:** `add` takes agent profiles, `remove` takes IDs. `nMinusOne`
  tests losing each agent separately. `fleet` changes pool slots, capacity
  or replica count. `extraReplicas: 1` adds one wherever the pool exists;
  `replicas` fixes the count. Both reuse profiles in ID order and respect
  placement constraints.
- **Step cost:** `sensitivity` tests each step 20% faster and each pool
  with one extra agent, separately. `steps` takes a step name or
  `project/pipeline/step`. `transferSpeed: 2` halves measured transfer time.
- **Retries:** `steps: { upload: { retry: { attempts: 2, delayMs: 1000 } } }`
  replaces the recorded policy and backoff with one retry after one second.
  Omitting `maxDelayMs` uses the SDK ceiling of 36,500 days; setting it to
  zero retries immediately.

### Model a fault

Faults start at a window-relative `at` and last for `duration` or until
the window ends. `recoveryTime` runs from the first fault until service
returns and the ready queue falls to its pre-fault size.

- `drain` stops new placements. `disconnect` allows 15 seconds of continued
  execution and 30 seconds for receipt reconciliation. `crash` loses
  active attempts immediately. Unknown outcomes become indeterminate
  unless the step allows one recovery repeat. Lost mutable workspaces
  cannot be recreated.
- A coordinator or database `outage` pauses grants and result commits.
  Actual database failure and failover timing are outside the model.
- `failure`, `timeout` and `latency` apply at attempt start. Ordinary
  failures can retry; timeouts cannot. `storage` selects the measured
  transfer portion across buckets. `probability` is drawn per matching
  attempt for command faults and once per event for fleet, service and
  traffic faults.

## Exercise a different TypeScript branch

Replay follows recorded decisions, treats signal and child waits as fixed
delays and runs captured children independently. It cannot predict a new
parent branch or run-group admission order. To let the pipeline react to a
fault, supply local fixtures:

```sh
cd examples/simulation
nebula simulate scenario.ts --workload workload.json \
  --flow pipeline.ts --fixtures fixtures.json
```

The [pipeline](../../examples/simulation/pipeline.ts) retries the cache
check before `catch` runs, waits one virtual second and requests a rebuild.
Each arrival gets a fresh VM with the same input. The workload sets queue
and priority. In [fixtures.json](../../examples/simulation/fixtures.json),
each step needs a `duration` including any `transfer`. JSON `output`
defaults to `null`. Step names take precedence over handler names.

This mode supports timers, placement and up to 256 simultaneous flows.
It rejects child runs, external signals, environment resolution and
run-level concurrency groups. A local [typed scenario](../../examples/simulation/scenario.ts)
can import relative helpers and default-export `scenario(...)` from
`@nebula/sdk/simulation`. Node APIs, application handlers, wall-clock time
and `Math.random` are unavailable.

## Interactive API

Use `GET /api/simulations?capture=1` to export a workload. Send a JSON
scenario to `POST /api/simulations` with `X-Nebula-Action: schedule`.
Both take `project`, `pipeline`, `from` and `to` as query parameters using
the [Insights time range](../operations/observability.md). The server
accepts one request at a time with a 30-second budget, 1 MiB request body,
100 iterations, 24 sweep points and 10,000 playback events. Use the CLI
for larger studies or TypeScript scenarios.
