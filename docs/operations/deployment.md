# Deploy and operate a coordinator

[Documentation](../README.md) · [Distributed execution](distributed-execution.md) · [HA runbook](../../deploy/README.md)

Use one coordinator per SQLite database. Start with [local workers](distributed-execution.md)
or use [PostgreSQL replicas](#run-postgresql-replicas) for failover.

## Serve over HTTPS

A non-loopback listener requires a private administrator `NEBULA_TOKEN`,
`--tls-cert` and `--tls-key`. Use a certificate valid for the client-facing
hostname. Provision persistent database and artifact paths for the service:

```sh
nebula serve --listen :7331 --db /var/lib/nebula/runs.db \
  --artifacts /var/lib/nebula/objects --timeout 5m --shutdown-grace 30s \
  --tls-cert /etc/nebula/tls.crt --tls-key /etc/nebula/tls.key
```

Add host grants only for trusted workloads. To run processes exclusively on
workers, set `--no-local-exec` and grant execution on both the coordinator
and agents. For agent mutual TLS, add `--agent-ca FILE` to `serve` and
`--tls-cert FILE --tls-key FILE` to `agent enroll` and `agent`. Workers still
need credentials.

Open the dashboard to [create the administrator](access.md). From a client
with administrator credentials, check the exact HTTPS endpoint:

```sh
export NEBULA_SERVER=https://ci.example.org:7331
nebula whoami
nebula doctor --server "$NEBULA_SERVER" --json
nebula cluster
```

`doctor --server` checks leadership, database reads, the latest 32 runs,
recovery, worker availability, version skew, certificate expiry, providers,
scheduling pressure and artifact access, including the S3 ownership marker.
Warnings suggest next steps. Errors return a nonzero exit status. Omit both
`--server` and `--json` for an offline database check. See
[observability](observability.md) for monitoring.

## Stop and restart safely

On SIGTERM or Ctrl+C the coordinator returns 503 for `/readyz` and new
launches. Agent connections stay open while runs finish or reach a durable
wait. `--shutdown-grace` defaults to `5s`; `0s` skips the wait. Execution
deadlines still apply. Allow extra time for cleanup and journal commits.

Restart with the same binary, database, artifact store, grants and
`--no-local-exec` setting. Keep each agent's name and `--dir` for recovery.
Submitted runs wake on a matching coordinator. Standalone `resume` and
plain `serve` handle local runs. Queue pauses and agent holds persist.

**Check the original run ID before resubmitting** after a disconnect. Work
queued without start authorization can be rescheduled. In SQLite mode,
grace expiry stops executing attempts and records outcomes where possible.
A run may be canceled or an effect may remain uncertain.

Agents reconnect automatically and retain unacknowledged results. After
authorization, Nebula looks for a recorded outcome or a verified, unexpired
receipt before applying [step recovery](../concepts/durability-and-replay.md).
Commands can outlive a connection or lease. Opt into `recovery: "repeat"` only
where overlapping attempts are safe. Allow for the 30-second agent lease in
`serve --timeout` and `run --timeout`. A lost mutable workspace needs a new run.

| Symptom | Action |
| --- | --- |
| Launch returns 429 | Honor `Retry-After`. Check `maxRuns`, including group waiters. Accepted restart work gets the next available slots. |
| Active runs exceed `maxRuns` | Let previous reservations drain. On restart, owners of outstanding remote permits can temporarily exceed the limit to reconcile receipts. |
| `scheduler ready limit exceeded` | Bound fan-out with `map` or reduce competing work before increasing `maxReady`. |
| Waiting for a worker | Use `nebula explain RUN`. Check grants, queue pauses, labels and capacity. |
| A signal arrived but nothing resumed | Check the run tree for the owning child, key and deadline (`nebula inspect --tree` for local history). Verify the service has the original grants and database. |
| Uncertain effect or missing artifact | Check the external system using the invocation's idempotency key. For SQLite, run `nebula verify --db runs.db --artifacts objects` with the actual paths. See [storage recovery](storage.md). |

## Take a worker out of service

As an administrator, use **Infrastructure → Agents → Maintenance** or the
CLI. Preview the impact on the `build` pool, then service one worker:

```sh
nebula maintenance plan --pool build --batch-size 2 --since 24h
nebula maintenance enter builder --wait --timeout 20m
```

The read-only plan replays historical work with one batch absent at a time.
Compare throughput, queue depth, P95 and unfinished work. A stalled pipeline
had arrivals and zero completions. Check warnings about losing the last
provider of a label, pool or handler, especially without history.

**Wait for `maintenance` or “Safe to stop”** before stopping the worker.
Maintenance blocks new placements while letting pinned workspaces finish.
`--wait` reports active attempts, workspace pins and pending receipts.
Even at zero counts, `verifying` can mean the coordinator is waiting for
receipt confirmation. Keep the agent connected. A wait timeout leaves the
hold in place; check `nebula agent inspect builder` for remaining blockers.

A separate drain or quarantine can prevent pinned work from finishing.
Resolve the cause and release that hold, or cancel the affected run.
Holds persist across restarts and leave active commands running.

Reconnect with the original `--dir`, name and credentials. Releasing
maintenance or quarantine requires a healthy connection and reconciled work:

```sh
nebula agent inspect builder
nebula maintenance exit builder
```

## Upgrade compatible agents

Use an explicit build version. Obtain the manifest from the **target**
binary (here in `./next/`). Your deployment system installs it; Nebula
controls admission and verifies each batch.

```sh
./next/nebula version --json > target.json
nebula upgrade check --pool build --manifest target.json
nebula upgrade plan --pool build --manifest target.json --batch-size 3 --since 24h
nebula upgrade start --pool build --manifest target.json --canary 1 --batch-size 3
nebula upgrade status
```

`check` exits nonzero for blockers. `plan --version V` can preview an unknown
release; starting that upgrade requires the manifest. Omit the target to
match the coordinator build. The first batch defaults to one canary.
`--min-available N` counts healthy agents accepting work, including upgraded
ones. By default the largest batch can go offline with at least one survivor
in groups of two or more. A single-agent selection may go fully offline.

1. Wait for the listed agents to reach maintenance. Replace only those
   binaries. Preserve state, credentials, labels and capacity.
2. Check `nebula upgrade status`. Run `nebula upgrade advance` to verify
   build, protocol, health, scheduling fingerprint and pending work before
   release. Repeat for each batch. If capacity falls short between batches,
   restore it and advance from `ready`.

`nebula upgrade abort` stops progression and preserves holds. Inspect
affected agents and exit maintenance when safe. For automation, pass
`--revision N` from `upgrade status --json` to `advance` or `abort`.
See the [HA runbook](../../deploy/README.md#maintenance) for rollback.

## Run PostgreSQL replicas

Use two or more copies of the same binary, one writable PostgreSQL primary
and one routed HTTPS address. Follow the [HA runbook](../../deploy/README.md)
for provisioning, Compose, systemd, Kubernetes, credentials, backups and
offline object cleanup. Fence the old primary and use synchronous replication
to preserve acknowledged commits on database failover.

For a direct launch, stage [config.json](../../deploy/config.json) and
[s3.json](../../deploy/s3.json) with a fresh bucket prefix. Supply the
[coordinator and storage credentials](../reference/configuration.md),
including `BUILDER_TOKEN` for `builder`. Use a unique replica name on each
host, keeping configuration and grants identical:

```sh
nebula serve --listen :7331 --postgres --replica west \
  --config /etc/nebula/config.json --no-local-exec --allow-exec \
  --s3-config /etc/nebula/s3.json --artifacts /var/cache/nebula \
  --tls-cert /etc/nebula/tls.crt --tls-key /etc/nebula/tls.key
```

- **Routing:** Send traffic only to a replica returning 204 on `GET /leaderz`.
  `GET /livez` returns 204 on standbys too. Standbys return 503 with
  `Retry-After` for application requests.
- **Submissions:** Use portable published bundles or `run --remote`.
  PostgreSQL requires `--no-local-exec` and an explicit `agents` map
  (`{}` for live enrollment only). Omit `--db`, `--file`, `--source` and
  watched `--project` directories.
- **Artifacts:** With S3, `--artifacts` is a private disposable cache. Agents
  and coordinators must reach the bucket; only coordinators need S3 credentials.
  S3 works with SQLite too. Without S3, replicas using artifacts need the
  same durable volume at the same path. Back up the volume or S3 owner marker.
- **Handoff:** A new leader restores permits before accepting work. A live
  agent can continue an exact, unexpired authorization without starting again.
  It keeps commands running up to 15 seconds after disconnect and stays
  drained while handling adopted work. Mutable workspaces cannot migrate
  between sessions. Check the original ID and reconcile external effects.
  **Infrastructure → Agents** shows the leader, epoch, recent replicas,
  recovery, storage traffic and failovers.
