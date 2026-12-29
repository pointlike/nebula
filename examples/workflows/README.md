# Four small workflows

[Examples](../README.md) · [Debugging](../../docs/guides/debugging.md) · [Signals](../../docs/guides/signals-and-events.md)

Start at the repository root with [Nebula on your PATH](../../docs/getting-started/installation.md).
For the shop examples, install Node.js 22.18+, npm, `sh`, `tar` and
`sha256sum`. Keep this shell open and use fresh run IDs on repeats.

```sh
d=$(mktemp -d)
shop=examples/workflows/shop
```

To run the [Node tests](../workflows.test.ts) too, use `npm ci` and
`node --test examples/workflows.test.ts`.

## Try a release without publishing

```sh
nebula dev examples/release.ts --fixtures examples/workflows/release.json
```

The [scenario](release.json) supplies an approved review. Change `"approve"`
to `"reject"` and save. The publish call disappears. Replace the review
reply with `{ "missing": true }` to stop there, then type `advance 10m`
to expire the review. The [Node test](../workflows.test.ts) shares the step
replies and delivers the approval after two virtual minutes.

## Local

[CI](../ci.ts) reads the package → dependencies map at run time, snapshots
the shop once and tests the changed package and its transitive consumers.
Each wave starts at most two children at once. The default `money` change
tests all four packages; `--input '{"changed":"cart"}'` tests just cart and receipt.

```sh
nebula run --db "$d/local.db" --id ci --file "$shop/graph.json" \
  --source "$shop" --allow-exec --artifacts "$d/objects" examples/ci.ts
nebula inspect --db "$d/local.db" --id ci --tree
```

[Partitions](../partitions.ts) totals comma-separated integer amounts and
hashes the ordered partition summaries. Change the split (1–64) independently
of concurrency (1–8). Resume reuses completed results. Only pure hashes opt
into one replacement after a lost result; the tests inject that interruption.

```sh
batch='{"cents":"1,2,3,4,5","partitions":3,"concurrency":2}'
nebula run --db "$d/local.db" --id batch --input "$batch" examples/partitions.ts
nebula resume --db "$d/local.db" --id batch --input "$batch" examples/partitions.ts
```

[Release](../release.ts) packs offline and tests the unpacked npm package.
Review the logged candidate digest, then send `approve` or `reject` within
ten minutes. Only approval publishes a channel directory and checksums to
the artifact store. A failed publish fails the run and logs the candidate.

```sh
release() {
  nebula "$1" --db "$d/local.db" --id release --allow-exec \
    --source "$shop" --artifacts "$d/objects" examples/release.ts
}
release run
nebula signal --db "$d/local.db" --id review-1 --key stable --data '"approve"' release release.reviewed
release resume
# Substitute the returned artifact.digest:
nebula export --artifacts "$d/objects" sha256:… "$d/export"
(cd "$d/export/stable" && sha256sum -c SHA256SUMS)
```

[Events](../events.ts) runs the same [pager](page.ts) as the project.
The log stands in for sending the page. Reply within a minute, or the
workflow waits five seconds, retries with `outage:2`, then escalates after
another minute. Repeating the same signal returns `duplicate`.

```sh
nebula run --db "$d/local.db" --id page examples/events.ts
nebula signal --db "$d/local.db" --id answer-1 --key outage:1 --data '"sam"' page page.acknowledged
nebula resume --db "$d/local.db" --id page examples/events.ts
```

## Coordinator

Start a loopback coordinator with the fixture grants and [event source](nebula.ts).
Use the same `PAGER_KEY` in the sending shell.

```sh
export PAGER_KEY=$(openssl rand -hex 32)
nebula serve --listen 127.0.0.1:7331 --project examples/workflows --db "$d/server.db" \
  --file "$shop/graph.json" --source "$shop" --allow-exec --artifacts "$d/remote-objects"
```

From another terminal with `nebula` on PATH (the coordinator resumes waits):

```sh
export NEBULA_SERVER=http://127.0.0.1:7331
nebula run --remote --id ci examples/ci.ts
nebula run --remote --id batch examples/partitions.ts
nebula run --remote --id release examples/release.ts
nebula signal --id review-1 --key stable --data '"approve"' release release.reviewed
```

Under **Automation → Sources → pager**, copy the endpoint into `PAGER_URL`.
Send the same event twice: one receipt, one run. Set `RUN` to its ID from
the delivery history, then answer the first page. Reusing an ID with changed
content returns HTTP 409. Deduplication lives in the coordinator; the simulator
checks the event mapping and advances the clock without storing receipts.

```sh
post() { curl -fsS "$PAGER_URL" -H "Authorization: Bearer $PAGER_KEY" --json "$1"; }
open='{"id":"open-1","type":"incident.opened","data":"api"}'
post "$open"
post "$open"
post '{"id":"ack-1","type":"page.answered","data":{"runId":"'"$RUN"'","key":"api:1","responder":"sam"}}'
```
