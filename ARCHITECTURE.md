# How Nebula runs a pipeline

[Documentation](docs/README.md) · [First pipeline](docs/getting-started/first-pipeline.md)

Pipeline code decides what to do next. The Go engine decides when work
can run. An executor runs each step with the capabilities its host grants.

```mermaid
flowchart LR
    P["Pipeline in Sobek"] <-->|Tasks and results| E["Go engine"]
    U["CLI and dashboard"] <-->|Coordinator API| E
    E <-->|Run history| H[(SQLite or PostgreSQL)]
    E -->|Ready steps| S["Scheduler"]
    S --> W["Local or remote worker"]
    W -->|Outcomes| E
    W <-->|Artifacts| A[(Disk or S3)]
```

In a standalone run the VM, scheduler and local worker live in one
process. A named run adds SQLite history. A coordinator shares its
scheduler across runs and can lease work to remote agents. The CLI and
browser use the coordinator's API to launch and inspect those runs.

## One build, two checks

Suppose a host provides four handlers: `build`, `unit`, `integration`
and `publish`. The [Go integration test](internal/orchestration/run_test.go)
uses this pattern:

```ts
import { all, pipeline, step } from "@nebula/sdk"

type Image = string
const build = step<string, Image>("build")
const unit = step<Image>("unit")
const integration = step<Image>("integration")
const publish = step<Image>("publish")

export default pipeline("release", async (commit: string) => {
  const image = build(commit)
  await all([unit(image), integration(image)])
  await publish(image)
})
```

1. `build(commit)` creates a lazy task. No worker starts yet.
2. `all` requests both checks. They depend on the same task, so the
   engine builds the image once.
3. When the image is ready, the scheduler can run the checks in parallel.
   If either fails, `all` collects both outcomes and throws.
4. Only a successful join reaches `publish`. The task already has a
   result, so this step uses the same image.

The graph grows as the program runs. A pipeline can read a package
manifest, loop over the packages it finds and start a different set of
checks on every run.

## What survives a restart?

The engine records decisions and results in a journal. On resume, it runs
the pipeline code again, checks each request against that history and
supplies recorded results. A durable timer or signal wait can release the
worker and the VM until the run is ready to continue.

There is one important limit. A worker can send a payment and then lose
its connection before recording success. The journal alone cannot tell
whether money moved. Nebula stops on an uncertain effect by default.
Use an idempotency key and an explicit recovery policy when repeating a
step is safe. See [interrupted attempts](docs/internals/replay.md#interrupted-attempts-and-idempotency).

## Where the boundaries are

Nebula compiles TypeScript or JavaScript and runs the result in an embedded
[Sobek](https://github.com/grafana/sobek) VM. Only run trusted code: the
VM shares a process with the host. File access,
commands and calls to external systems go through registered handlers.
The scheduler checks worker capabilities before dispatch. Large files
travel as artifact references; orchestration works with small JSON values.

## Implementation notes

| Area | Details |
| --- | --- |
| [Runtime and SDK](docs/internals/runtime.md) | Module loading, host calls, fixtures, lazy tasks and dependencies |
| [Replay and recovery](docs/internals/replay.md) | Journal, retries, reruns, child runs and signals |
| [Projects and events](docs/internals/projects.md) | Publication, identity, authorization and delivery receipts |
| [Scheduling](docs/internals/scheduling.md) | Admission, leases, fairness, failover and agent upgrades |
| [Observation](docs/internals/observation.md) | Dashboard projections, progress, metrics and logs |
| [Simulation](docs/internals/simulation.md) | Workload sampling, virtual time and fault injection |
| [Artifacts and storage](docs/internals/storage.md) | Workspaces, caches, retention and restore |

[Verification history](benchmarks/verification.md) records earlier
experiments and their limits. For repeatable checks, see the
[benchmark runner](benchmarks/README.md) and [release process](RELEASE.md).
