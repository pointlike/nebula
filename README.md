# Nebula

Nebula is a local-first pipeline engine for build jobs and workflows. Write the
control flow in TypeScript or JavaScript. Go runs it in an embedded Sobek VM
and dispatches named steps. Only the steps have access to host I/O.

**Status: early implementation.** Run local builds in private workspaces, store
immutable artifacts and optionally record a named run in SQLite for inspection
and recovery. See the [architecture](ARCHITECTURE.md) for the execution model.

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

## Build and test a C program

With `make` and `cc` on your `PATH`, run the [build example](examples/build.ts):

```sh
go run ./cmd/nebula run --allow-exec --source examples/hello \
  --artifacts ./objects --jobs 2 examples/build.ts
```

```ts
import { all, exec, pipeline, source } from "@nebula/sdk"

export default pipeline("build", async () => {
  const tree = source()
  const compile = (mode: string) => exec(`build-${mode}`, {
    input: tree,
    argv: ["make", `MODE=${mode}`],
    outputs: ["bin/hello"],
    cache: { tools: ["cc"] },
  })
  return await all([compile("debug"), compile("release")])
})
```

Both builds consume one snapshot of [the source directory](examples/hello/Makefile).
Each can write `config.h` and `bin/hello` without touching the checkout or the
other build. The runnable example also executes each binary in a fresh workspace
and checks its mode. Process output goes to stderr. Stdout contains two small
artifact references named `debug` and `release`.

To try the release binary, substitute its `sha256:…` digest and choose a new
destination directory:

```sh
go run ./cmd/nebula export --artifacts ./objects sha256:… ./release
./release/bin/hello release
```

- `--source DIR` grants `source()` access to one tree. Put the artifact store
  and any SQLite database outside it. Snapshots support regular files and
  directories, including executable files and empty directories.
- `--allow-exec` enables host commands **for trusted pipelines and sources**.
  A workspace is a private working copy, not an OS sandbox. Arguments are passed
  literally. The process gets `PATH`, private `HOME` and `TMPDIR` directories,
  and any variables declared in `env`.
- `exec` starts in an empty workspace when `input` is omitted. Declare relative
  `outputs` to capture files or directories as one tree. Omit `outputs` for a
  check with no artifact. A nonzero exit or missing output fails the step.
- `--artifacts DIR` is required for either grant. Use `--timeout 30m` for long
  builds; the default run timeout is 30 seconds.

## Reuse unchanged builds

Run the C example twice with the same artifact store. On the second run, both
compilations report `cache hit` on stderr. The two executable checks still run.
This works with or without SQLite.

Caching is **opt-in per output-producing command**. Use `cache: {}` when the
command and declared inputs fully determine its outputs. Nebula fingerprints
the program in `argv[0]` automatically. Here `make` also calls `cc`, so the
example declares `tools: ["cc"]`. Use `cache.version` to pin other dependencies
such as an external SDK or system header set. Leave `cache` off for side effects
or inputs you cannot pin.

- Changing the input tree, arguments, declared environment, outputs, tools or
  version invalidates the affected build. Touching a file without changing
  its contents or executable bit does not. Reuse is scoped to the pipeline
  directory and artifact store.
- `--no-cache` runs new commands without reading or updating the cache index.
  Remove `objects/cache` to discard the example's index while keeping artifacts.
- For named runs, `inspect` includes the cache key and `hit`, `miss` or `bypass`
  decision, with a reason for misses and bypasses. Use a fresh ID for a new
  build. `resume` uses recorded results regardless of the current cache.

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
Supply the same pipeline, JSON input, grants and artifact store. Resume verifies
recorded artifacts and stops if one is missing or corrupt. Use a new ID to
rerun the work, for example after editing source files.

The engine saves a batch's outcomes together before resuming the pipeline.
If the process stops after dispatch but before those outcomes are saved,
Nebula reports an unknown outcome and refuses to repeat the batch. The database
contains step outputs, including text returned by `readText`.

Omit `--db` and `--id` for an in-memory run. Use `--jobs N` to cap simultaneous
handlers or `--jobs 1` for serial execution.
