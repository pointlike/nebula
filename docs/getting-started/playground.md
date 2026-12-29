# Explore a local fleet

[Documentation](../README.md) · [First pipeline](first-pipeline.md) · [Full tour](../../examples/playground/README.md)

The Playground runs a small online shop on your machine. Try the steps
below to see how agents share work, how a queue fills up and how an
approval resumes a deployment. All orders and deployments are examples.

## Start with a quiet dashboard

Use a trusted checkout on Linux with Go 1.26+, Node.js 22.18+, npm,
`/proc`, `sh`, `grep` and GNU coreutils. The launcher builds the CLI,
starts agents and **runs host commands**. It keeps its own data and
credentials in `examples/playground/.state`.

If you already have a saved Playground, reuse its profile and seed.
A running instance can switch to quiet mode with `./scenario.sh quiet`.

From the repository root:

```sh
cd examples/playground
./start.sh --quiet --profile quick --port 0 --duration 5m
```

Open the printed URL and sign in as `admin` with the printed password.
Leave this terminal open. Run the following commands in a second
terminal in `examples/playground`. The quick profile uses one local
agent and three remote worker processes on the same machine.

## Trace a checkout

```sh
./scenario.sh run storefront/checks
```

Open the printed run link and select **Timeline**. One worker builds a
checkout package. Four pricing tests share it, two at a time. Click a test
to inspect its logs.

![Timeline of the checkout tests running in two parallel pairs](../images/timeline.png)

To reproduce the graph on the [project page](../../README.md), run:

```sh
./scenario.sh run analytics/transform '{"partitions":6}'
```

Open **Graph** and expand the `rollup` group. Each step reports the
total for one range of orders. `merge-sales` combines all six results.

## Approve a canary

```sh
./scenario.sh run storefront/deploy
```

Open the link. When the run waits, choose **Review signal** or select
`approval` under **Steps**. Enter `review-1` as the message ID and
`"approve"` (including the quotes) as the JSON data. Click **Send signal**.

![The deployment receives an approval, checks the canary and promotes it](../images/approval.gif)

The rollout writes a traffic plan to an artifact. Try a new run with
`"reject"` to see which steps it skips.

## Find a bottleneck

```sh
./scenario.sh run media/transcode
./scenario.sh run media/transcode
```

Both runs need the only encoder. Open **Queues** and look at `media`.
Each encode takes about 18 seconds in the quick profile. While the
second run is waiting, add another encoder:

```sh
./scale.sh media 2
```

Watch the second job start. Other workers can be idle while an encoder
is busy because agents have different capabilities.

## Stop and return

Press Ctrl+C in the launcher or run `./stop.sh`. The five-minute timer
also stops this session. Your history stays on disk. Restart with the
same profile to keep exploring. `./reset.sh` deletes this Playground's
state, including passwords and run history.

The [full tour](../../examples/playground/README.md) covers automatic
runs, worker loss, permissions and capacity planning.
