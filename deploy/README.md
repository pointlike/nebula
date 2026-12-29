# Operate an HA coordinator

[Documentation](../docs/README.md) · [Deployment](../docs/operations/deployment.md)

Choose **one** deployment below. Two replicas share PostgreSQL and S3. Only
the elected leader serves clients and agents. The `builder` agent runs host
commands for trusted pipelines; give it a dedicated execution environment.
Use portable submissions (no coordinator `--source`, `--file` or `--project`).

## Provision once

- **PostgreSQL:** provision a dedicated UTF-8 database and schema-owning role
  on PostgreSQL 14 or newer (tested on 16). Use a private search path and
  one writable primary. Keep its volumes and backups outside the application
  lifecycle. All replicas need the same database, search path, DDL permissions
  and transaction advisory locks. Connect directly to the primary endpoint;
  avoid read splitting and transaction pooling. Fence the old primary before
  promoting another. Use synchronous durable replication for failover without
  lost commits. A stale promotion can lose both leases and recorded effects.
- **S3:** provision a private, versioned bucket. Edit [s3.json](s3.json) with
  a dedicated prefix and regional path-style SigV4 HTTPS endpoint reachable
  by replicas **and agents**. Require strong read-after-write, conditional
  PUT and multipart completion, `UploadPartCopy`, ETags and content lengths.
  Start with an empty prefix. Allow `ListBucket` under it, reads, writes,
  multipart copy/abort, deletion only in `staging/`, and enough bucket
  visibility for missing keys to return 404. First use creates
  `.nebula-owner`. Keep this marker and the same endpoint, region, bucket
  and prefix when replacing a coordinator. Startup checks the marker.
  Expire abandoned multipart uploads and old staging data, never `sha256/`
  or `.nebula-owner`. Synchronize clocks; treat presigned URLs as secrets.
  A signed GET lasts one minute. A staging part PUT lasts 15 minutes and
  cannot publish an object on its own.
- **Network:** replace `nebula.example.com` throughout with the routed DNS
  name. Restrict backend port 7331 to trusted networks. Use TCP passthrough
  for HTTPS and long-lived WebSockets. The public probes are `GET /livez`
  (204 on both) and `GET /leaderz` (204 on the ready leader, 503 otherwise).
  Route only to backends passing `/leaderz`. Standbys reject requests with 503.

## Configuration and trust

Stage these files outside Git in `/etc/nebula`. Distribute only the files
needed by each role. Keep replicas on the same build, grants and configuration,
with unique replica names and private, disposable artifact caches.

- [config.json](config.json) and the edited `s3.json` for coordinators. See
  [configuration](../docs/reference/configuration.md) for field names and defaults.
- `tls.crt` (PEM chain) and `tls.key` for coordinators. Include the routed DNS
  name in the server SANs and `nebula` for the Kubernetes agent. Restrict key
  access to the service account (UID 10001 in Compose).
- `ca.crt` for all roles: a PEM trust bundle covering the server, PostgreSQL
  and S3, including relevant public roots. Clients use `SSL_CERT_FILE`.
- `coordinator.env` and `builder.env`: materialize from a secret manager as
  mode 0600 files for the launcher, one literal `NAME=value` per line without
  shell quotes. Example `coordinator.env` (replace placeholders; URL-encode
  credentials; add `NEBULA_S3_SESSION_TOKEN` for temporary keys):

```dotenv
NEBULA_POSTGRES_URL=postgres://nebula:PASSWORD@primary.example.com:5432/nebula?sslmode=verify-full&sslrootcert=/etc/nebula/ca.crt
NEBULA_S3_ACCESS_KEY=ACCESS_KEY
NEBULA_S3_SECRET_KEY=SECRET_KEY
NEBULA_TOKEN=ADMIN_TOKEN
BUILDER_TOKEN=BUILDER_SECRET
```

`builder.env` contains only `NEBULA_AGENT_TOKEN=BUILDER_SECRET`. Generate
independent admin and worker tokens (`openssl rand -hex 32` per token).
Give each worker its own identity and private persistent `--dir` for receipts.
Never scale copies of the same identity.

To [enroll workers](../docs/operations/distributed-execution.md#enroll-a-worker-while-the-coordinator-runs)
without restarting replicas, use the routed URL for enrollment and connection.
Keep the credential in the worker's `--dir`. Set `"agents": {}` for a fleet
with only live enrollments. Static agents need a unique name and `tokenEnv`
on every replica. Create their destination pools before adding them to an
existing installation.

PostgreSQL persists enrollments, [operational settings](../docs/operations/administration.md)
and management history. Queue definitions and operational limits in `config.json`
seed the first startup. Use `nebula admin plan` and `nebula admin apply` for
subsequent updates. A reviewed plan remains valid across a leadership change
if the installation and revision still match and its dependencies are valid.

For agent mTLS, mount a dedicated client CA bundle on the coordinators and add
`--agent-ca /etc/nebula/agent-ca.crt` to `serve`. Mount an individual client
certificate and key only on its agent. Add `--tls-cert /etc/nebula/client.crt`
and `--tls-key /etc/nebula/client.key` to `agent` and `agent enroll`.
The worker still needs its own credential.

## Deploy

Use the same [verified release](../RELEASE.md) for all processes. For containers,
build from the Linux release directory for the target architecture. Run commands
from the repository root:

```sh
export NEBULA_IMAGE=registry.example.com/nebula:$(git rev-parse --short=12 HEAD)
docker build -f deploy/Dockerfile -t "$NEBULA_IMAGE" ../nebula-release
```

### Docker Compose (2.30+)

```sh
docker compose -f deploy/compose.yaml config --quiet
docker compose -f deploy/compose.yaml up -d
```

Point DNS to the router host on port 7331. [HAProxy](haproxy.cfg) checks both
replicas over TLS. Only the router publishes a port. This covers process
failure on one host; host HA needs separate nodes and redundant routing.
Preserve the `builder` volume across replacements. Avoid printing resolved
Compose configuration: it contains credentials.

### systemd

Install `nebula` as `/usr/local/bin/nebula` and the relevant [unit](systemd/)
in `/etc/systemd/system/` on each host. Create unprivileged system users
`nebula` on coordinator hosts and `nebula-agent` on workers. After
`systemctl daemon-reload`, start the appropriate unit on each host:

```sh
systemctl enable --now nebula@nebula-a.service   # first coordinator
systemctl enable --now nebula@nebula-b.service   # second coordinator
systemctl enable --now nebula-agent@builder.service  # worker
```

On the load balancers, install [haproxy.cfg](haproxy.cfg) with HAProxy 3.2+
and `ca.crt`. Resolve `nebula-a` and `nebula-b` to the individual hosts;
validate with `haproxy -c -f /etc/haproxy/haproxy.cfg` before reload.

### Kubernetes

Use a dedicated namespace, two schedulable nodes and a default CSI storage
class supporting `ReadWriteOncePod`. Size requests and storage for the workload.
Push the image and set `NEBULA_IMAGE` to its registry digest reference. In the
target namespace, provision Secrets with restricted RBAC and encryption at rest:

```sh
d=/etc/nebula
kubectl create configmap nebula-config --from-file="$d/config.json" \
  --from-file="$d/s3.json" --from-file="$d/ca.crt"
kubectl create secret tls nebula-tls --cert="$d/tls.crt" --key="$d/tls.key"
kubectl create secret generic nebula-coordinator --from-env-file="$d/coordinator.env"
kubectl create secret generic nebula-builder --from-env-file="$d/builder.env"
for file in deploy/kubernetes/nebula.yaml deploy/kubernetes/builder.yaml; do
  sed "s|registry.example.com/nebula:release|${NEBULA_IMAGE:?}|g" "$file" | kubectl apply -f -
done
```

Route external TCP traffic to Service `nebula:7331`. Its only ready endpoint
is the leader. **1/2 Ready is healthy** for the StatefulSet. `Parallel` starts
both replicas; `OnDelete` requires explicit pod replacement after updates.
Check the leader endpoint with `kubectl get pods,endpointslices`.

## Verify and recover service

From a trusted client with the admin `NEBULA_TOKEN` injected:

```sh
export NEBULA_SERVER=https://nebula.example.com:7331 SSL_CERT_FILE=/etc/nebula/ca.crt
curl -sS --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}\n' "$NEBULA_SERVER/leaderz"
nebula cluster
nebula run --remote --id "smoke-$(date +%s)" deploy/smoke.ts
```

Expect 204, one leader, two recent replicas, `builder` connected and a tree
digest from the agent's S3 upload. In staging, stop the leader and check for a
new epoch, agent reconnection and a successful fresh smoke run. Restore the
stopped replica. Budget for the ~5 s lease **plus** recovery and routing delay.
The agent stops disconnected work after 15 seconds. The examples use the
30-second execution default for the smoke test. For longer jobs, raise
`--timeout` on both `serve` and `run`.

Alert on no leader, repeated elections, missing replicas, transfer failures,
stuck recovery and low disk space. For 503s, check each probe directly, then
PostgreSQL availability, lag, transaction locks, TLS and coordinator logs.
Honor `Retry-After`. Check the original run ID and external idempotency key
before retrying an uncertain submission. Never edit lease rows to force election.

With `--metrics`, watch `nebula_coordinator_epoch`,
`nebula_coordinator_renewal_seconds`, `nebula_recovering_attempts`,
`nebula_archive_failures_total` and `nebula_archive_{upload,download}_bytes_total`.
Counters restart each term. S3 traffic measures coordinator-observed
publication and reads (including verification), excluding direct agent
downloads. `/api/cluster` exposes recent elections and
replica heartbeats to administrators. A replica disappears from the recent
list after 15 seconds without a heartbeat.

## Maintenance

For [compatible agent upgrades](../docs/operations/deployment.md#upgrade-compatible-agents),
keep the coordinator running. Preserve each worker's private directory,
including the receipt spool and epoch file, even when the worker looks idle.

To stop a rollout, `nebula upgrade abort`. An active batch stays isolated.
If the previous binary is compatible, restore it externally, inspect each
reconnected agent, then run `nebula maintenance exit AGENT`. A rollback
report compares known release contracts. Test backups and migrations
separately. Keep the prior binary and its digest.

For coordinator replacement, incompatible contracts or a full restore:

1. **Quiesce.** Block new submissions and triggers. Finish or cancel outstanding
   work (including waits), then run `nebula maintenance enter builder --wait`
   for the example worker. Wait for [clearance](../docs/operations/deployment.md#take-a-worker-out-of-service)
   on every worker. Stop agents, then all coordinators including standbys;
   disable automatic replacement (scale workloads to zero on Kubernetes).
2. **Back up.** Keep PostgreSQL base backups and WAL for point-in-time recovery.
   At a stopped checkpoint, record the restore point and snapshot the bucket
   versions and agent state. Save the build digest, grants, configuration and
   secret versions with it. Protect backups separately and rehearse isolated
   restores with triggers and external effects blocked. HA recovery requires
   the authoritative database and bucket backups.
3. **Upgrade.** Test schema compatibility on a restored copy first. Unless
   release notes explicitly permit mixed versions, replace coordinators and
   agents together while stopped. Start replicas, confirm a single leader,
   start agents and check health. Release maintenance on each serviced
   worker (`nebula maintenance exit builder` in this example). Smoke test
   before reopening traffic.
4. **Rollback.** Quiesce and fence the failed installation. Revert the build
   and configuration only if the stored schema and history are compatible.
   Otherwise restore the matched PostgreSQL, S3 and receipt checkpoint with
   the original build and logical bucket location. Reconcile external effects
   since that point before resuming; never let both copies execute work.

**Rotation:** processes read credentials at startup. For CA changes, distribute
overlapping trust first, replace leaf certificates, then retire old roots.
Refresh the router and clients too. For PostgreSQL/S3, stage valid replacement
credentials, restart standbys then the leader and verify before revoking old
credentials; allow in-flight signed transfers to finish. Refresh session keys
before expiry. For admin or agent tokens, quiesce and switch every replica and
affected client together to prevent failover restoring old access. Recreate
Compose containers, restart systemd units or replace pods after updating secrets.

### Offline verification and cleanup

Quiesce and back up first. Keep automatic restarts disabled. Use the same
environment as the coordinator. Every offline command obtains a new
leadership term; wait for any crashed leader's lease to expire. `doctor`,
`verify`, `storage`, `pin`, `unpin` and `prune` accept `--postgres`. Use
native PostgreSQL tools for physical checks, compaction, backup and restore.

```sh
nebula doctor --postgres
nebula verify --postgres --s3-config /etc/nebula/s3.json
nebula storage --postgres --s3-config /etc/nebula/s3.json --config retention.json
nebula prune --postgres --s3-config /etc/nebula/s3.json --config retention.json
# After reviewing the preview:
nebula prune --postgres --s3-config /etc/nebula/s3.json --config retention.json --apply
```

Without `--s3-config`, verification covers the database only. With it,
`verify` reads and hashes every canonical archive and checks for missing
or inconsistent exports. For example, put
`{"retention":{"unusedArtifacts":"30d"}}` in a separate `retention.json`.
Run this rule offline only. Give the maintenance identity conditional
`DeleteObject` on `sha256/` and use an endpoint enforcing `If-Match`.
Reserve that permission for offline maintenance. Keep bucket versions
for at least the database recovery window. New objects released by run
retention become candidates on the **next** pass.

If logs report `an interrupted S3 sweep blocks election`, the
`nebula_leader.sweeping` interlock survived the lease. Stop and fence the collector
and every replica, revoke the collector's credentials, confirm no outstanding
DELETE can still arrive, and reconcile object versions against the stopped
backup. Only after resolving the interruption, clear the cleanup interlock
on the primary with `UPDATE nebula_leader SET sweeping=false WHERE singleton
AND sweeping AND expires<=clock_timestamp()` in the instance schema. Leave
the epoch and lease fields alone. Run `verify` before restoring traffic.
