# Write a process handler

[Documentation](../../docs/README.md) · [Handlers, secrets and resources](../../docs/guides/extensions.md)

A handler can be any program that reads JSON on stdin and returns JSON on
stdout. Start with [JUnit XML in Python](junit/summary.py) or
[invoice arithmetic in JavaScript](invoice/invoice.mjs). Both use only
their language's standard library. Run the following from the repository
root with `nebula` on `PATH`.

## Define the step

The [JUnit pipeline](../junit.ts) calls `ci.junit` with an XML string. To
expose the same step to other pipelines, export a typed reference:

```ts
import { extension } from "@nebula/sdk"

export const summarize = extension("ci.junit", {
  input(value) {
    if (typeof value !== "string") throw TypeError("Expected XML")
    return value
  },
  output(value) {
    const { total, failed, skipped } = value as Record<string, number>
    if (![total, failed, skipped].every(n => Number.isSafeInteger(n) && n >= 0)
        || failed + skipped > total) throw TypeError("Invalid test counts")
    return { total, failed, skipped }
  },
})
```

Call `await summarize(xml)` or pass the task to another step. Nothing
executes until the result is needed. `input` receives the resolved argument
and returns the value used for scheduling and dispatch. `output` receives
the successful JSON response. A rejected input prevents dispatch. Throwing
from `output` rejects the shared task after the successful effect is
recorded. Both decoders must be synchronous and deterministic for replay.

See the [SDK reference](../../docs/reference/sdk.md) for wire types and
the [extension tests](../../sdk/extension.test.ts) for typed mocks and
simulation fixtures. If TypeScript annotations suffice, use
`step<(order: Order) => Invoice>` as in [invoice.ts](../invoice.ts).
The wire input is `null` for zero arguments,
the argument itself for one and an array for several.

## Install the program

Keep the executable files in a dedicated directory with
[`extension.json`](junit/extension.json) at its root:

```json
{
  "name": "junit",
  "version": "1.0.0",
  "protocol": 1,
  "handlers": {
    "ci.junit": { "command": ["python3", "summary.py"] }
  }
}
```

The operator chooses the bundle with `--extension DIR`. This grants **host
execution as the worker account** even on a host where `exec` is limited to
containers. An extension gets a private working copy and clean environment
with the worker's filesystem and network privileges. Review
the bundle, validate incoming data in the handler itself and keep secrets
out of the bundle, arguments, diagnostics and results. A caller can use
`step()` directly and bypass an SDK decoder.

- Bundle names are unique (up to 64 characters). Handler names are unique
  across bundles (up to 128 characters). Both use dot-separated segments;
  handlers need at least two. Each segment starts with an ASCII letter or
  digit and may also contain `_` or `-`. The `workspace` and `nebula`
  handler namespaces are reserved, regardless of case. Versions are
  labels up to 64 characters: start with a letter or digit and use ASCII
  letters, digits, `.`, `_`, `+` and `-`.
- Each `command` is literal argv, without shell expansion. Start with a
  program on `PATH` or a bundled executable such as `./bin/summarize`.
  The working directory is the bundle root. Use at most 128 arguments
  including the executable, 16 KiB per argument and 64 KiB for the manifest.
- Install up to 64 bundles and 128 handlers per host. Use regular files and
  directories only, with no symlinks. Each bundle is limited to 32 MiB and
  2,048 entries; together they may use 64 MiB and 8,192 entries. Keep the
  agent state, build products and source checkout outside these directories.

## Exchange one request and result

Each attempt starts a fresh process. Read stdin through EOF. For example,
an anonymous run sends:

```json
{"protocol":1,"handler":"ci.junit","input":"<testsuite><testcase/></testsuite>","idempotencyKey":""}
```

The program exits successfully with one UTF-8 JSON value on stdout:

```json
{"total":1,"failed":0,"skipped":0}
```

- The environment contains `PATH`, private `HOME` and `TMPDIR` and, with
  trace propagation enabled, `TRACEPARENT`. Files written in the working
  directory are discarded. Keep any durable state in the external system.
- Stdout is limited to 1 MiB including whitespace. Overflow stops the
  process. Use stderr for logs; at most 1 MiB per attempt is forwarded,
  with normal log delivery and retention limits. Invalid or oversized
  results are non-retryable. A nonzero process exit can use the step's
  ordinary retry policy.
- A named run supplies a stable `idempotencyKey` across retries, recovery
  and hosts for one logical step. Use it to deduplicate effects in the
  receiving service. Only opt into [repeating an interrupted step](../../docs/concepts/durability-and-replay.md)
  when repeating the effect is safe. An anonymous run has no stable key.

With [file bindings](../providers/README.md), the handler also receives
the requested paths in its environment. Stderr is suppressed and detectable
credential echoes in stdout fail the attempt. A bundle can declare separate
credential providers; their private requests and environment grants are
independent of the step protocol.

## Check it and run real fixtures

```sh
nebula extension check examples/extensions/junit --json
nebula extension test examples/extensions/junit
nebula check examples/junit.ts --extension examples/extensions/junit
nebula run examples/junit.ts --extension examples/extensions/junit
nebula extension test examples/extensions/invoice --json
```

`extension check` snapshots the directory, validates the manifest and
optional fixtures, and checks the executable without invoking it. With an
interpreter it only checks for the interpreter itself, such as `python3`.
`extension test` requires [`tests.json`](junit/tests.json) and runs the
actual commands. Use test services for any external effects. For example:

```json
[
  {
    "name": "one pass",
    "handler": "ci.junit",
    "input": "<testsuite><testcase/></testsuite>",
    "output": { "total": 1, "failed": 0, "skipped": 0 }
  },
  {
    "name": "reject an unrelated document",
    "handler": "ci.junit",
    "input": "<invalid/>",
    "exitCode": 2
  }
]
```

Provide 1–128 uniquely named cases in a UTF-8 file up to 1 MiB. Each case
requires `name`, `handler`, `input` and exactly one expectation: `output`
(including `null`), a positive `exitCode`, `invalidResult: true` or
`timeout: true`. Object key order and equivalent decimal spellings do not
matter; array order does. Set `"limit": "500ms"` to override the 5-second
case deadline (at least 1 ms and less than 30 s). The suite has a 30-second
deadline. All cases are validated before execution. Reports omit payloads
and handler logs; a failed test gives a nonzero CLI exit status.

Fixture comparisons preserve decimal precision. JavaScript `number` can
round large integers when the SDK reads the response. Send exact IDs as
strings and keep integer fields between `-9007199254740991` and
`9007199254740991` inclusive. Both commands warn about unsafe integers
and decimals that change on a round trip through `number`. With `--json`,
the optional `warnings` array identifies the affected cases.

### Test file bindings

Use the array format for unbound cases. For files, wrap the array
in `{"version":2,"cases":[...]}`. A case can include `bindings` keyed
by environment variable. The handler receives temporary file paths in
those variables, just as on a worker. For example:

```json
{
  "bindings": {
    "TOKEN_FILE": "synthetic-token",
    "SIGNER": {
      "type": "hmac.signer/v1",
      "config": { "label": "release" },
      "secrets": { "key": "fixture-key" }
    }
  }
}
```

Use only synthetic UTF-8 strings (1–65,536 bytes each). A case can have
up to 16 variables and 16 secret values including resource aliases. Files,
host variables and providers cannot be selected as value sources. The
fixtures ship in the bundle and affect its digest. The handler still runs
as trusted host code using protocol 1.

Try `nebula extension test examples/providers/signer --json` with Python 3.
The [signer cases](../providers/signer/tests.json) exercise a valid resource
and a rejected resource type without contacting a provider.

## Run on a worker

Use three terminals, a fresh database and a fresh agent directory. For
this loopback example set the same `NEBULA_AGENT_TOKEN` on the coordinator
and worker. If authentication is enabled, set a distinct `NEBULA_TOKEN`
on the coordinator and client.

```sh
# Coordinator: authorize the bundle without running it here.
nebula serve --listen 127.0.0.1:7331 --db junit.db \
  --no-local-exec --record-simulation --extension examples/extensions/junit

# Worker: install the bundle and Python 3 here.
nebula agent --name reports --dir ./reports-state \
  --connect http://127.0.0.1:7331 --extension examples/extensions/junit

# Client: submit the same pipeline.
export NEBULA_SERVER=http://127.0.0.1:7331
nebula run --remote --id report-1 examples/junit.ts
nebula extensions
nebula extension inspect ci.junit --agent reports --since 24h
```

For other machines follow the [agent setup](../../docs/operations/distributed-execution.md).
The operator installs the handler separately from the submitting client
or any published package. The coordinator and worker each read their own
copy at startup. A remote-only coordinator needs the entire bundle to
compute the pin. Only execution hosts need the interpreter. Agents must
negotiate protocol v6 and match the bundle name, version, protocol,
handler list and digest.

**Preserve the exact directory for recovery.** The SHA-256 digest covers
relative paths, directories, file bytes (including `extension.json` and
`tests.json`) and file execute bits. Moving a bundle or reordering flags
is safe. Editing files after startup does not change a running host's
snapshot. A change to any granted handler bundle changes the profile for
all named runs using that set, even ones that never called it. Restore the
original grants to resume them. The digest excludes host tools, libraries
and the OS; provision those consistently.

## Diagnose queued work and preview removal

| Symptom | Action |
| --- | --- |
| `unknown extension handler` | Check the exact namespaced key in `extension.json` and supply `--extension DIR` on the execution host. |
| `cannot start extension command` | Check the worker's `PATH` or the bundled program's execute bit. Run `extension check` on that host. |
| `extension stdout must be one UTF-8 JSON value` | Remove banners, logs and extra records from stdout. Write one JSON value, even for an empty result (`null`). |
| `extension completed but result collection or cleanup failed` | Check the external system for the effect before repeating it. Preserve the idempotency key. |

`nebula explain RUN` shows placement constraints. Check **Agents →
Extensions** or `nebula extensions --json` for a missing grant, mismatched
digest, unavailable provider or disabled handler. `nebula doctor --server URL`
reports counts. These fleet diagnostics require administrator access.

`nebula extension inspect HANDLER` replays recent demand on today's fleet
and compares it with a replay that removes **all handlers in the bundle**
for the window. Other bundles and machine capacity stay available. Repeat `--agent`
for a subset or omit it for all available providers. The default window is
`24h`. A newly stalled pipeline had completions in the baseline and none
in the projection. Check the warnings for missing history, incomplete
samples and replay limits. A preview never runs a handler or changes a host.
