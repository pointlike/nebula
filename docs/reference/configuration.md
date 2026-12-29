# Configuration

[Documentation](../README.md) · [Administration](../operations/administration.md) · [CLI reference](cli.md)

## Where settings live

| Change | Source | When it takes effect |
| --- | --- | --- |
| Database, TLS, credentials, OIDC, static agents, local pool, host execution grants | `serve` flags, environment, `--config` and `--s3-config` | Process startup. Keep replicas aligned. |
| Initial queues, capacity, retention and event limits | `serve --config FILE` | First coordinator startup with `--listen` or `--project`. |
| Queues, pools, project policy, system defaults and limits, cleanup, grants | Dashboard or [admin declaration](../operations/administration.md) | Saved in the database on apply. |
| Pipeline inputs and execution defaults | [Project definition](../guides/projects.md) and pipeline **Settings** | New launches. |
| Worker identity and capacity | `agent --dir`, credentials, host flags and [enrollment](../operations/distributed-execution.md) | Worker registration and connection. |

On restart or PostgreSQL leadership change, Nebula restores the saved
configuration, enrollments, queue pauses and agent holds before recovery.
Startup logs identify the mode, seeded or restored revision and retention
source. Plain `serve` and offline `storage` and `prune` have
[separate retention rules](../operations/storage.md).

## Which launch settings win?

For a catalog launch, take the **first supplied value in each row**, reading
left to right. Execution overrides and launching older revisions require
administrator access.

| Field | Precedence |
| --- | --- |
| Queue | `--queue` → pipeline settings → pipeline definition → project `defaultQueue` → system `defaultQueue` → `default` |
| Priority | `--priority` → pipeline settings → pipeline definition → project `defaultPriority` → system `defaultPriority` → `normal` |
| Parallel steps | `--jobs` → pipeline `jobs` → automatic (`GOMAXPROCS`, minimum 2) |
| Turn timeout | `--timeout` → pipeline `timeout` → system `defaultTimeout` → `serve --timeout` (default `30s`) |
| Execution identity | A binding requires the exact pinned revision and service account. Otherwise use the caller or `system:automation` for triggers. Children inherit the parent's identity. |

The lowest applicable ceiling wins: system `maxParallelism` and `maxTimeout`,
project `limits.maxParallelism` and `limits.maxTimeout`, and `serve --timeout`
for every turn. A turn includes queue time. A wake after durable suspension
gets a fresh turn. For longer jobs, raise both the requested budget and the
coordinator ceiling.

`run --remote` submits a module directly. CLI overrides take precedence over
the definition, then system defaults apply. Its fallback timeout is `30s`
even if the coordinator ceiling is higher. Standalone `run` uses local flags,
definition and built-in defaults.

A nonempty project `allowedQueues` list blocks launches outside it.
`allowedPools` intersects with [execution grants and boundaries](../operations/access.md)
and step requirements. A new queue weight affects future scheduling decisions.
Lowering concurrency lets existing reservations drain. Permissions are
checked again before new work starts.

### Inspect a decision

As an administrator, compare a preview with a run's admission record:

```sh
nebula config explain catalog/release --jobs 12 --timeout 5m
nebula config explain --run RUN_ID --json
```

Previews accept `--revision`, `--priority`, `--queue`, `--jobs` and `--timeout`.
Compare requested and effective values, sources, constraints and any block
reason. The dashboard shows these in pipeline settings and the launch form.
Run details preserve the original decision across restarts. Older runs can
lack this record. For current placement, use `nebula explain RUN_ID`.

## Coordinator JSON

Example `serve --config` file for a named worker and two queues:

```json
{
  "schemaVersion": 1,
  "agents": { "builder": { "pool": "build", "tokenEnv": "BUILDER_TOKEN" } },
  "localPool": "general",
  "queues": {
    "ci": { "weight": 3, "maxConcurrentRuns": 8 },
    "batch": { "weight": 1 }
  },
  "maxRuns": 128,
  "maxReady": 100000,
  "preemptForCritical": false
}
```

The [coordinator](../../deploy/config.json) and [S3](../../deploy/s3.json)
files each accept one UTF-8 JSON object. Field names are case-sensitive.
Unknown fields, duplicate keys and `null` are errors. Omitting `schemaVersion`
selects version 1. This file format version is independent of the saved
configuration revision.

The following fields go at the top level of the coordinator file or under
`settings` in an admin declaration. Numeric values in this table must be
positive when supplied. Omit a field to use its initial default or keep its
current managed value.

| Field | Initial default | Meaning |
| --- | --- | --- |
| `maxRuns` | 128 | Active runs, including those waiting for a run group. |
| `maxReady` | 100,000 | Ready step attempts. |
| `preemptForCritical` | `false` | Allow critical work to interrupt eligible restartable steps. |
| `maxPendingEvents` | 10,000 | Pending events per source. |
| `maxPendingBytes` | 67,108,864 (64 MiB) | Pending payload bytes per source. |
| `auditRetentionDays` | 90 | Audit log retention, 1–3650 days. |
| `deliveryRetentionDays` | 30 | Delivery history retention, 1–3650 days. |

`queues` and `retention` are top-level sections in both formats. Queue
`weight` must be positive; `maxConcurrentRuns: 0` means unlimited.
Automatic cleanup of runs and objects starts disabled. The coordinator
seeds pools from `localPool` (default `general`) and configured agents.
Create a new destination pool before adding a static agent to an existing
installation. Set system `defaultQueue`, `defaultPriority`, `defaultTimeout`,
`maxParallelism` and `maxTimeout` in managed `settings`. Use duration
strings such as `"30s"` or `"5m"` for timeouts.

## Endpoints and credentials

- **CLI:** `--server URL` → `NEBULA_SERVER` → most recent saved login →
  `http://127.0.0.1:7331`. `NEBULA_TOKEN` overrides the credential saved for
  that server. Logins live in `nebula/credentials.json` under the user config
  directory. An absolute `NEBULA_CONFIG_DIR` selects `credentials.json` in
  that directory. Use a private directory and file, without symlinks.
  On Unix, use permissions `0700` for the directory and `0600` for the file.
- **Execution:** `run --server URL` requires `--remote`. `doctor` checks a
  live coordinator only with an explicit `--server`.
- **Coordinator:** `NEBULA_TOKEN` is the administrator secret;
  `NEBULA_RUN_TOKEN` optionally enables the shared runner. `oidc.secretEnv`
  names the environment variable containing the client secret. See
  [sign-in and access](../operations/access.md).
- **Agent:** `agent-credentials.json` in `--dir` takes precedence over
  `NEBULA_AGENT_TOKEN`. For a static agent, match that token to the value
  of its coordinator `tokenEnv`. Keep every worker, runner and admin secret
  distinct. `"agents": {}` allows live enrollment and disables the shared
  worker token.
- **Storage:** `--postgres` reads `NEBULA_POSTGRES_URL`. `--s3-config`
  specifies `endpoint`, `region`, `bucket` and `prefix`; supply
  `NEBULA_S3_ACCESS_KEY`, `NEBULA_S3_SECRET_KEY` and, for temporary
  credentials, `NEBULA_S3_SESSION_TOKEN`. See [deployment](../operations/deployment.md).
