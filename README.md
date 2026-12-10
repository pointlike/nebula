# Nebula

Nebula is a local-first pipeline engine for build jobs and workflows. Write the
control flow in TypeScript or JavaScript. Go runs it in an embedded Sobek VM
and dispatches named steps. Only the steps have access to host I/O.

**Status: early implementation.** Run in memory or record a named run in SQLite
for inspection and recovery. See the [architecture](ARCHITECTURE.md) for the
execution model and plans for workers and a Solid.js dashboard built with Ark UI.

## Run a pipeline

From the repository root with Go 1.26+:

```sh
go run ./cmd/nebula run --file README.md --input '{"label":"Nebula"}' examples/manifest.ts
go test ./...
```

The [manifest pipeline](examples/manifest.ts) reads the granted file once, computes
its digest and line count in parallel, then decides whether to log a summary.
The CLI writes the JSON result to stdout and logs to stderr. Node.js is optional.

```ts
import { all, pipeline, step } from "@nebula/sdk"

const readText = step<void, string>("readText")
const sha256 = step<string, string>("sha256")
const lineCount = step<string, number>("lineCount")

export default pipeline("inspect", async () => {
  const text = readText()
  const [digest, lines] = await all([sha256(text), lineCount(text)])
  return { digest, lines }
})
```

Calling a step or pipeline creates a lazy `Task<T>`. Pass it to another step
to declare a dependency, or `await` it to get the result. Consumers of the
same handle share one invocation. `step<Input, Output>(name)` references a
[Go handler](cmd/nebula/main.go) by name. Use one JSON value for input and
output; use an object for multiple fields.

The CLI provides `sha256`, `lineCount` and `log`. `--file` adds `readText`
for one host-selected UTF-8 file up to 1 MiB. Without that flag the example
fails with `step "readText" is not registered for this run`. The VM supports
only the embedded `@nebula/sdk` import. It has no Node APIs, `fetch`, timers,
`Date` or `Math.random`. Use trusted pipelines: the VM runs in the CLI process.

esbuild strips types. To check the example separately, run `tsc -p examples`
with TypeScript 5.9.

## Record, inspect and resume

Give a run a unique ID and a SQLite file. The database is created on first use:

```sh
go run ./cmd/nebula run --db runs.db --id first --file README.md examples/manifest.ts
go run ./cmd/nebula inspect --db runs.db --id first
go run ./cmd/nebula resume --db runs.db --id first --file README.md examples/manifest.ts
```

`inspect` prints a JSON trace with step outcomes, attempts, data dependencies
and control dependencies. Here, `sha256` and `lineCount` both consume the result
of `readText`; `log` waits for their `all` join.

`resume` reruns the control flow with recorded results. On a completed run it
returns the original result without reading the granted file or logging again.
Supply the same pipeline, JSON input and file grant. Use a new ID to rerun
the work, for example after editing the file.

The engine saves a batch's outcomes together before resuming the pipeline.
If the process stops after dispatch but before those outcomes are saved,
Nebula reports an unknown outcome and refuses to repeat the batch. The database
contains step outputs, including text returned by `readText`.

Omit `--db` and `--id` for an in-memory run. Use `--jobs N` to cap simultaneous
handlers or `--jobs 1` for serial execution.
