# Nebula CLI

[Documentation](../README.md) · [Installation](../getting-started/installation.md) · [First pipeline](../getting-started/first-pipeline.md)

Use `nebula --help` for the command list, `nebula run --help` for run flags
and `nebula version --json` for the build and compatibility versions.
Put flags before positional arguments: some commands stop parsing at the
first path or name. Run the examples below from the repository root.

## Work on a pipeline

```sh
nebula describe examples/manifest.ts
nebula check examples/manifest.ts
nebula run --json --input '{"version":"2.1"}' examples/manifest.ts
```

The [manifest pipeline](../../examples/manifest.ts) plans two archive names.
Look for `linux` and `mac` under `result`.

| Command | Use it to |
| --- | --- |
| `nebula init [DIR]` | Create a [project](../guides/projects.md) without overwriting files. Choose `--template minimal` (default), `build` or `automation`. |
| `nebula describe [FILE or DIR]` | See inputs, defaults, bounds and example arguments. `--json` returns an array of local pipelines. |
| `nebula check [FILE or DIR]` | Check declarations, grants, `--input JSON` or a trigger mapping. `--json` returns diagnostics; errors exit 1. |
| `nebula dev FILE [--fixtures FILE]` | [Debug interactively](../guides/debugging.md), run one pass with `--once`, or get a report with `--json`. Use `--from RUN --db PATH` to try edits against recorded results. |
| `nebula run FILE` | Execute locally. `--input` takes JSON; omission uses declared defaults or `null`. Use `--progress` for step timings and attempts on stderr. |
| `nebula env list [FILE]`, `env inspect NAME [FILE]`, `env check [FILE]` | Inspect [build environments](../guides/builds.md). `env check` resolves images and can pull layers. |
| `nebula export --artifacts DIR DIGEST DEST` | Extract a tree into a new directory. |

`describe` and `check` default to the current project's `nebula.ts` or
`nebula.json`. For a single file, `--module-root DIR` lets imports reach
above its directory. Give `run` the same root.

### Grants and limits

- `log(message)` needs no grants. Pass small values as JSON with `--input`.
- `--allow-read DIR` grants `snapshot(path)` read-only access under `DIR`.
  Use `.` for the whole root. There's no default read grant. For remote
  runs, set the grant on `serve`.
- `--allow-exec` permits host commands; `--container-runtime docker` or
  `podman` permits container commands. Both are independent of `--allow-read`.
- `--artifacts DIR` is required locally for any of the three grants above.
  Keep the store outside the [read root](../guides/builds.md#choose-a-source-directory).
- `--extension DIR` grants trusted host code independently of `--allow-exec`.
  Repeat it for multiple bundles. `--bindings FILE` configures
  [secrets and resources](../guides/extensions.md).
- `--jobs N` caps simultaneous steps (1–1,000,000; `0` selects automatic sizing).
  `--timeout 2m` sets the budget for one execution turn. Standalone runs
  use explicit flags, then pipeline settings, then automatic parallelism
  and a 30-second timeout. See [Configuration](configuration.md) for coordinator limits.

## Record, inspect and repeat

Use a fresh ID for each named run. `run` can create the SQLite file;
`inspect`, `resume` and `rerun` need existing history.

```sh
db=$(mktemp -d)/runs.db
nebula run --db "$db" --id first examples/manifest.ts
nebula inspect --db "$db" --id first
nebula resume --db "$db" --id first examples/manifest.ts
nebula rerun --db "$db" --steps 6 --dry-run first
```

- `inspect` prints a JSON trace with dependencies, attempts, errors and timings
  in microseconds. Add `--tree` for child runs and `--after INVOCATION` to page.
- `resume` continues the same run using recorded results. Supply the original
  build, code, input and grants, including the same absolute paths for
  `--allow-read` and `--artifacts` when used. A completed run returns its
  result. `--progress` also works here.
- `rerun SOURCE` starts a new attempt from a finished root run's saved code
  and inputs. `--failed` selects failed steps; `--steps 6,7` selects invocation
  IDs. Both include downstream work. `--steps 6,7 --only` runs just those
  steps with recorded arguments. Preview with `--dry-run` before repeating
  external effects. Use `--id NEW` to choose the new ID.
  See [Durability and replay](../concepts/durability-and-replay.md).
- `nebula signal --db PATH --id MESSAGE --key KEY --data JSON RUN NAME`
  returns `accepted` or `duplicate`. Reuse the message ID for the same delivery.
  Omit `--db` to send to a coordinator. See [Signals and events](../guides/signals-and-events.md).

Omit **both** `--db` and `--id` for an in-memory local run. Keep saved
history private: it includes source, inputs, results and logs. `--previews`
shows small step values in the dashboard. Logs remain visible without it.

## Read an execution outcome

By default, the CLI prints the pipeline's JSON value or a wait receipt.
A pipeline can return a value that looks like a receipt. For scripts, use
`run --json`, `resume --json` or `rerun --json`. After successful flag parsing,
stdout carries one object, including `id` when known. Logs and diagnostics
go to stderr.

| Outer `status` | Fields | Exit |
| --- | --- | --- |
| `passed` | `result`: any JSON value, including `null` | 0 |
| `waiting` | `wakeAt`: Unix microseconds; optional `reason` | 0 |
| `accepted` | `id`: coordinator accepted the request | 0 |
| `failed` | `error.code` and `error.message` | 1 |

`{"status":"passed","result":{"status":"waiting"}}` is a completed run.
Branch on `error.code`: `command_failed` for validation or setup,
`execution_failed` for execution, `coordinator_failed` for a request error,
rejection or incompatible reply. Flag parsing errors use the usual CLI
diagnostics. A successful `rerun --dry-run` prints its JSON plan even with `--json`.

An attached `run --remote --json` requests `envelope: true` and requires
`X-Nebula-Result: v1` in the response. If the request fails or the reply
cannot be confirmed, check the run ID before resubmitting. `run --remote --detach`
and `rerun --remote` report acceptance (HTTP 202). Open the dashboard for the
final result.

## Use a coordinator

For submissions, select the coordinator with `--server URL`, `NEBULA_SERVER`
or a saved login, in that order. The fallback is `http://127.0.0.1:7331`.
For `run --remote` and `rerun --remote`, omit `--db` and local grants.

| Command | Effect |
| --- | --- |
| `nebula serve --db PATH` | Wake due standalone runs with matching grants. |
| `nebula ui --db PATH [--port 7331]` | View local history in the [dashboard](../guides/dashboard.md). |
| `nebula serve --project DIR` | Watch a project, start the coordinator and dashboard on loopback, and enable [automation](../guides/automation.md). Use `--listen HOST:PORT` to choose the listener or serve without a watched project. |
| `nebula run --remote [--detach] FILE` | Submit the file and its imports. Set `--id` to choose a run ID. Use `--priority` and `--queue` to request scheduling settings. |
| `nebula publish [DIR]`, `publish --project NAME FILE` | Publish a [project](../guides/projects.md) or one pipeline. A revision captures orchestration code; `snapshot(path)` reads under the coordinator's `--allow-read` root. |
| `nebula pipelines`, `launch [--revision DIGEST] PROJECT/PIPELINE` | List published pipelines or launch one and receive the accepted run ID. |
| `nebula cluster [RUN]`, `explain RUN` | Inspect scheduling and find out why a run is waiting. |
| `nebula priority RUN LEVEL`, `pause QUEUE`, `unpause QUEUE`, `cancel RUN`, `preempt RUN` | Adjust scheduling, stop a run, or interrupt a restartable attempt. |

## Other commands by task

Prefix each command with `nebula`. Follow the linked guide for examples and
the required access.

| Guide | Commands |
| --- | --- |
| [Observability](../operations/observability.md) | `insights [RUN]`, `compare BASELINE CANDIDATE` read local SQLite history and print JSON. `doctor --server URL` checks a live coordinator. |
| [Simulation](../guides/simulation.md) | `simulate capture --out FILE` saves a workload; `simulate --workload FILE SCENARIO` models capacity and failures. |
| [Access](../operations/access.md) | `login`, `logout`, `whoami`, `user`, `team`, `service-account`, `token`, `grant`, `revoke`, `access`, `audit` |
| [Administration](../operations/administration.md) | `admin check`, `admin describe`, `admin plan`, `admin apply`, `admin export`, `admin history`, `admin status`, `admin list`, `queue`, `pool` |
| [Configuration](configuration.md) | `config explain PROJECT/PIPELINE`, `config explain --run ID` |
| [Distributed execution](../operations/distributed-execution.md) | `agent --connect URL`, `agents`, `agent inspect`, `agent invite`, `agent enroll`, `agent move`, `agent disable`, `agent enable`, `agent revoke`, `drain`, `undrain`, `quarantine`, `unquarantine` |
| [Deployment](../operations/deployment.md) | `maintenance plan`, `maintenance enter`, `maintenance exit`, `upgrade check`, `upgrade plan`, `upgrade start`, `upgrade status`, `upgrade advance`, `upgrade abort` |
| [Extensions](../guides/extensions.md) | `extension` and `provider` support `check`, `test` and `inspect`. Also `extensions`, `providers`, `resources`, `resource inspect`, `resource check`, `secrets list`. |
| [Storage](../operations/storage.md) | `storage`, `prune` (preview until `--apply`), `pin`, `unpin`, `doctor`, `verify`, `compact`, `backup`, `restore` |
