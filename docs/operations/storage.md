# Manage storage and retention

[Documentation](../README.md) · [Deployment](deployment.md) · [Recovery](../../RELEASE.md#compatibility-and-recovery)

Run maintenance on the database host. Replace the default SQLite path
`runs.db` and artifact store `objects` with your paths. Omit `--artifacts`
for database-only operations.

**Automatic cleanup is off by default.** `nebula prune` previews changes
unless you add `--apply`. First inspect usage, pin runs you need and
[back up the database](#check-back-up-and-restore-sqlite).

## Inspect usage and protect runs

```sh
nebula storage --db runs.db --artifacts objects
nebula pin --db runs.db build-01
nebula prune --db runs.db --older-than 90d
```

Use an existing run ID for `build-01`. **Pinning any member protects the
whole run tree**, including logs and previews. Release it with
`nebula unpin --db runs.db build-01` when the data can expire. `storage`
and `prune` accept `--json`.

Open **Storage** on the [dashboard](../guides/dashboard.md) for the same
report. On a coordinator this requires administrator access. For local
reports, use `nebula ui --db runs.db --artifacts objects` and optionally
`--config policy.json`.

- **By pipeline** ranks up to 100 groups by database payload. Shared files
  count once in the store. **Pinned runs** lists the first 100 pinned IDs.
- **By category** estimates reclaimable payload excluding SQLite indexes
  and row overhead. Database and write-ahead log (WAL) sizes measure
  actual files. Deleting rows usually frees pages for reuse while the
  file stays the same size.
- **Simulate cleanup → Preview cleanup** tests a copy of the rules, leaving
  the policy and data intact. Check eligible records, reusable database
  space and removable files separately. Copy the policy and dry-run command
  to the host and verify both paths.

For scripts, `GET /api/storage` returns the report. `POST /api/storage/plan`
takes the retention object itself, for example
`{"runs":"90d","logs":"14d","keepLast":20}`, with `X-Nebula-Action: schedule`.
Omitted rules are off for this preview. The response includes `report` and
`summary` with `applied: false`. Reports and previews share one scan slot;
concurrent requests return HTTP 429. Use the CLI for long scans.

On first open, SQLite backfills the recent-launch index for existing
catalog memberships. Allow extra startup time and free space. The
[150,000-launch benchmark](../../benchmarks/scale.md) used about 12 MB
extra with short IDs.

## Define a policy

Save this as `policy.json`. The offline commands use their own explicit
configuration, independent of the coordinator's saved policy.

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

Use whole days (`30d`) or a Go duration of at least one second (`36h`,
`15m`). Each omitted duration disables its rule. `--older-than` overrides
only `runs`. Applying a prune requires at least one duration.

| Rule | Effect |
| --- | --- |
| `runs` | Run history, including logs, previews, checkpoints and analytics. Age starts at completion. Retired IDs stay reserved. |
| `keepLast` | Protects the newest terminal root runs per project and pipeline from `runs` expiry. Uncataloged runs form one group. **Logs and previews can still expire.** |
| `logs`, `previews` | Remove these independently by age since completion. Retained runs keep private checkpoints for replay. |
| `revisions` | Age starts at creation. Protects current revisions and those needed by retained runs, execution or trigger pins, and pending or replayable deliveries. [Delivery retention](../reference/events.md) is separate. |
| `unusedArtifacts` | Uses modification time for unreferenced archives, stale cache entries and recognized temporary files and workspaces. Fresh cache entries protect their outputs. |

Nebula checks parent and child runs as a unit. Active, waiting, recoverable
and indeterminate runs are protected. An unfinished rerun protects its
source. Finished rerun attempts can expire independently.

**Keep important artifacts in a pinned named run or export them.** A digest
saved outside Nebula gives the file no protection. Local collection requires
a dedicated Nebula-owned store and Unix directory locking. Shared stores,
agent stores and unrecognized stores are protected. Busy stores, outstanding
submissions and new references can defer collection.

## Preview and apply

```sh
nebula storage --db runs.db --config policy.json --artifacts objects
nebula prune --db runs.db --config policy.json --artifacts objects
```

Review the counts and any skipped files. Once you have a backup and have
confirmed the paths and policy, repeat the preview command with `--apply`:

```sh
nebula prune --db runs.db --config policy.json --artifacts objects --apply
```

Each pass checks files, then revisions, then runs. A later pass can collect
newly released dependencies. After an interrupted SQLite prune, rerun the
same command. To return free pages to the filesystem, run
`nebula compact --db runs.db` during a quiet period. SQLite needs its writer
and additional disk space to rebuild the file.

## Enable scheduled cleanup

With `nebula serve --listen` or `--project`, set the saved policy in
**Administration → Settings → Retention** or in a [declaration](administration.md).
On first startup, `serve --config policy.json` can seed `retention`.
The coordinator reads its saved policy at startup and then hourly.

Plain `nebula serve` can apply an enabled file policy only to unmanaged
SQLite history while holding exclusive coordinator ownership. It refuses
an enabled file policy on managed history. Omit `retention` to wake
standalone runs with automatic cleanup disabled.

## Check, back up and restore SQLite

```sh
nebula doctor --db runs.db
nebula verify --db runs.db --artifacts objects
nebula backup --db runs.db --artifacts objects release.nebula
```

`doctor` runs SQLite's quick check. `verify` checks integrity, journal
ordering, checkpoints, pending signals, wakeups and catalog revisions.
With `--artifacts`, it also checks recorded outputs and hashes every archive.

`backup` creates a private, checksummed file from a live SQLite snapshot
and optional immutable archives. Include `--artifacts` on backup and restore
for builds. Cache entries, workspaces, host grants, agent state and external
services are excluded. Protect backups like the database: checksums detect
corruption but provide no authentication.

**Restore to new paths** with existing parent directories. Keep the backup,
database and store separate, without nesting or symlinks. Publishing files
requires hard-link support.

```sh
nebula restore --db restored.db --artifacts restored-objects release.nebula
nebula verify --db restored.db --artifacts restored-objects
```

Restore verifies the staged data and publishes the database last. An
interruption can leave an unused artifact directory. The new paths above
are for inspection. Before resuming, stop the old instance, arrange fresh
targets at the original paths and restore with the same build and original
grants, including the absolute `--allow-read` and `--artifacts` paths.
Reconcile any external effects since the snapshot before resuming work.

## PostgreSQL and shared objects

Stop all coordinators before offline maintenance. Set `NEBULA_POSTGRES_URL`
and use `--postgres` in place of `--db` and `--artifacts`. Add
`--s3-config FILE` to `storage`, `verify` or `prune` for authoritative S3
objects. PostgreSQL `unusedArtifacts` cleanup requires this option.

**An interrupted S3 sweep can block leader election.** Follow the
[recovery procedure](../../deploy/README.md#offline-verification-and-cleanup)
before restarting. Back up
PostgreSQL and shared objects separately; see [deployment](deployment.md).
