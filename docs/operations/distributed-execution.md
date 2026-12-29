# Schedule work across runs and machines

[Documentation](../README.md) · [Configuration](../reference/configuration.md) · [Deployment](deployment.md)

Run the [scheduling example](../../examples/scheduling.ts) locally from the
repository root. It logs each item and returns the list in input order.

```sh
nebula run examples/scheduling.ts
```

## Share capacity on one machine

Start a coordinator with a fresh SQLite database, local agent and
[dashboard](http://127.0.0.1:7331). Use a trusted machine: with
`NEBULA_TOKEN` unset, every caller has admin access here.

```sh
nebula serve --listen 127.0.0.1:7331 --db cluster.db --cpu 4 --memory-mib 4096
```

In a second terminal, submit the same pipeline and inspect the scheduler:

```sh
export NEBULA_SERVER=http://127.0.0.1:7331
nebula run --remote --id reports-1 examples/scheduling.ts
nebula cluster
```

`run --remote` requires admin access. It sends code, static imports and input;
the coordinator supplies the database, artifact store and host grants. Use a
fresh ID per run. `--detach` returns the accepted ID immediately. `--server URL`
overrides `NEBULA_SERVER`. Without `--remote`, `run` stays local.
For scoped [access](access.md), [launch a catalog pipeline](../guides/projects.md).

## Control concurrency

`map` keeps at most eight callbacks in flight per call. The `reports`
group allows four concurrent step attempts across all runs:

```ts
import { map, pipeline, step } from "@nebula/sdk"

// The same pipeline runs locally or through a shared coordinator.
const report = step<string>("log", {
  resources: { cpu: 0.25, memory: "8MiB" },
  concurrency: { group: "reports", limit: 4 },
})

export default pipeline("reports", async (items: string[] | null) =>
  map(items ?? ["first", "second", "third"], { concurrency: 8 }, async item => {
    await report(`Processed ${item}`)
    return item
  }),
  { priority: "normal" },
)
```

A step group can be a function of resolved arguments. All users of a live
group must agree on its limit. `simulate()` honors permits and records
normalized requests in `trace[i].scheduling`.

To limit **whole runs**, set a root pipeline option such as
`concurrency: { group: branch => "deploy:" + branch, policy: "latest" }`.

| Policy | When another run holds the group |
| --- | --- |
| `queue` | Wait in order. |
| `reject` | Fail immediately. |
| `latest` | Keep the active run and only the newest waiter. |
| `cancel-previous` | Keep the newest waiter and ask the active run to stop. |

Superseding another pipeline's runs requires operator access there. A
suspended run releases its place and rejoins in queue order on wake, without
repeating the supersession decision. A child in a group held by an ancestor
queues behind that ancestor.

## Match steps to workers

Set `resources` and `requires` on `step` or `exec`. For a [workspace](../guides/builds.md),
pass defaults as the third argument to `workspace(tree, body, options)` and
override them per `ws.exec`. Between commands the workspace keeps its disk
reservation and agent, releasing CPU, memory, slots and step permits.

| Request | Worker capacity or constraint |
| --- | --- |
| `cpu: 0.25` | Cores in increments of 0.001. A step defaults to 1 core. `--cpu` defaults to `GOMAXPROCS`. |
| `memory: "512MiB"`, `disk: "1GiB"` | Bytes or `KiB`, `MiB`, `GiB`, `TiB`. Requests default to zero. `--memory-mib`, `--disk-mib` and the separate attempt limit `--slots` default to 0 (unmetered). |
| `requires: { os: "linux", arch: "amd64", pool: "build", labels: ["gcc"] }` | All conditions must match. Use Go platform names and advertise labels with `--labels gcc,make`. |

Standalone runs reject impossible requests. A forbidden pool fails immediately.
A coordinator can wait for a busy or offline worker until `queueTimeout` or
the [turn timeout](../reference/configuration.md) expires. `snapshot(path)`
reads under the coordinator's `--allow-read` root. Workers receive the tree.

For Linux process quotas, point `--cgroup-root DIR` on the executing host
at a delegated cgroup v2 subtree. Enable the CPU controller. For memory
limits, also enable the memory controller.
With `cpu: { min: 1, preferred: 4 }`, commands can borrow spare CPU. The agent
lowers quotas before a neighbor starts. Without cgroups the scheduler reserves
the minimum and uses the preference for placement. Disk is accounting only.

## Run builds on a separate worker

Stop the first coordinator. Set the same private random secret as
`BUILDER_TOKEN` on the coordinator and `NEBULA_AGENT_TOKEN` on the worker.
[config.json](../../deploy/config.json) binds it to `builder` in pool `build`.
The worker needs Make and a C compiler.

```sh
# Coordinator: keep the checkout here and send process execution to workers.
nebula serve --listen 127.0.0.1:7331 --db builds.db --config deploy/config.json \
  --allow-read examples/hello --artifacts ./build-objects \
  --allow-exec --no-local-exec
```

```sh
# Worker: give this identity its own private, persistent directory.
nebula agent --connect http://127.0.0.1:7331 --name builder \
  --dir "$HOME/.nebula-builder" --cpu 4 --labels gcc --allow-exec
```

```sh
# Client: check that builder is connected, then submit.
export NEBULA_SERVER=http://127.0.0.1:7331
nebula agents
nebula run --remote --id build-1 examples/workspace.ts
```

**Use trusted pipelines and dedicated workers.** `--allow-exec` permits
host processes. Agents retain local caches, and authors influence the data
their commands receive. Keep one execution trust domain per coordinator.

For the [container example](../../examples/isolated.ts), replace `--allow-exec`
with `--container-runtime docker` on both processes and submit
`examples/isolated.ts`. Runtimes can differ. With `--no-local-exec` and
pinned image digests, only the worker needs a runtime and registry access.
Tags require a local CLI on the coordinator for resolution.

To revoke a static credential, rotate the secret named by `tokenEnv` or set
`"disabled": true` and restart the coordinator. With `agents` omitted, a shared
`NEBULA_AGENT_TOKEN` admits workers to an unlimited `general` pool for
unrestricted work only. Use individual credentials for trusted identities.
Across hosts, [configure HTTPS](deployment.md#serve-over-https) first.

## Enroll a worker while the coordinator runs

Use **Infrastructure → Worker pools** or an admin session on the target
coordinator. Skip pool creation if `build` exists.

```sh
nebula pool create build --max-agents 8
nebula agent invite builder-01 --pool build --ttl 15m
```

The single-use invitation binds the name and pool for 15 minutes by default
(maximum one hour). Reissuing replaces it. Deliver it privately as
`NEBULA_ENROLL_TOKEN` on the worker, then run:

```sh
nebula agent enroll --server https://ci.example.org --name builder-01 \
  --pool build --token-env NEBULA_ENROLL_TOKEN --dir "$HOME/.nebula-builder-01"
unset NEBULA_ENROLL_TOKEN
nebula agent --connect https://ci.example.org --name builder-01 \
  --dir "$HOME/.nebula-builder-01" --cpu 4 --labels gcc --allow-exec
```

Keep the URL, name and directory on restart. The directory holds
`agent-credentials.json` and unacknowledged results. For mutual TLS, pass
`--tls-cert` and `--tls-key` to both commands. Host flags still control
capabilities. Agents and coordinator negotiate v6 or v5. Offers include the
pinned environment; command inputs arrive at authorized start and artifact
transfers are scoped to that assignment.

To move an enrolled worker, wait for [maintenance clearance](deployment.md#take-a-worker-out-of-service).
The move forces a new handshake and preserves holds. Confirm reconnection
before exiting maintenance:

```sh
nebula pool create testing
nebula maintenance enter builder-01 --wait
nebula agent move builder-01 --pool testing
nebula agent inspect builder-01
nebula maintenance exit builder-01
```

- `nebula agent disable builder-01` blocks new connections and work. Authorized
  attempts can finish. `nebula agent enable builder-01` restores eligibility.
  Offline and disabled registrations count toward `maxAgents`.
- To retire an agent, wait for clearance, disable it, then run
  `nebula agent revoke builder-01`. This frees the seat and permanently
  revokes the credential. Reuse the ID with a fresh invitation and directory.

## Inspect and control scheduling

Open **Infrastructure → Queues** and select a waiting step to compare
requirements, priority and placement decisions on each agent. Assigned
steps count as queued until they start. Search applies to the current
50-step page, oldest first. The combined chart samples while open. A single
queue shows up to 30 minutes of activity since startup or failover.
**Live runs** includes runs waiting for admission.

```sh
nebula explain build-1
nebula cluster build-1
nebula agents --pool build --label gcc
nebula agents --unhealthy
nebula agent inspect builder
```

`explain` gives reasons and next steps for up to 100 invocations. Add
`--json` for compact output. Admins see more placement detail.
`cluster [RUN]` accepts `--server URL` before or after the ID.

**Infrastructure → Agents** shows capabilities, recent events, reservations
and last known capacity, even for offline agents. Pool, repeated label and
health filters intersect. Bulk controls include matching offline workers.
Name `local` explicitly for the embedded agent.

- **Priority:** `--queue` and `--priority` override root defaults. Nested
  work inherits them. `critical` can bypass queue shares, `high` takes
  precedence within a queue, `normal` and `low` age to `high`, and `idle`
  uses spare capacity. Use `--reserve-cpu 1` to keep a core for critical work.
- **Live controls:** `nebula priority RUN high` affects subsequent scheduling.
  `nebula pause QUEUE` and `nebula unpause QUEUE` control a queue.
  `nebula cancel RUN` requests cancellation.
- **Worker holds:** `nebula drain builder` blocks new placements, including
  workspace continuations. `nebula undrain builder` releases it. A manager
  can drain one agent; single-ID commands return JSON `true` on success,
  filtered commands return fleet views. Administrators can independently
  `quarantine` and `unquarantine` a suspect worker. Use
  [maintenance](deployment.md#take-a-worker-out-of-service) before stopping a worker.
- **Preemption:** Only opt into `preemption: "restart"` for work safe to
  repeat from scratch. `nebula preempt RUN` requests one interruption.
  `preemptForCritical` automates this when stopping one eligible attempt
  makes critical work fit. The executor must confirm cancellation. Each
  invocation allows two preemptions, separate from retries. Mutable workspace
  commands cannot opt in.
