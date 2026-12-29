# Build and test a C program

[Documentation](../README.md) · [SDK reference](../reference/sdk.md) · [CLI reference](../reference/cli.md)

The [build pipeline](../../examples/build.ts) compiles debug and release
versions of [hello.c](../../examples/hello/hello.c) from one snapshot.
Each build gets a private copy. Each test gets only its compiled binary.

## Run and export a build

Use trusted pipelines and sources: **`--allow-exec` runs processes with your
host permissions and network access.** The private working directory
provides no OS sandbox.

From the repository root, put `nebula`, `make` and `cc` on your `PATH`.
Choose a temporary filesystem that allows executables. Keep `work` for the
following examples.

```sh
work=$(mktemp -d)
nebula run --allow-exec --allow-read examples/hello \
  --artifacts "$work/objects" --jobs 2 examples/build.ts
```

Look for `Hello from debug!` and `Hello from release!` on stderr. Stdout
contains `debug` and `release` tree references. Replace `sha256:…` with
`release.digest` and choose a destination that doesn't exist yet:

```sh
nebula export --artifacts "$work/objects" sha256:… "$work/release"
"$work/release/bin/hello" release
```

The [build helper](../../examples/compile.ts) passes the output of one
`exec` into another:

```ts
const binary = exec(`build-${mode}`, {
  input: tree,
  argv: ["make", `MODE=${mode}`],
  outputs: ["bin/hello"],
  cache: { tools: ["cc"] },
})
await exec(`check-${mode}`, { input: binary, argv: ["./bin/hello", mode] })
```

- `--allow-read examples/hello` lets `snapshot(".")` capture that whole
  directory. Both builds share the same task, so Nebula reads it once.
- `--artifacts DIR` is required locally for `--allow-read`, `--allow-exec`
  or `--container-runtime`. Keep the store private and outside the directory
  granted by `--allow-read`. A tree reference includes `kind`, `digest` and `size`.
- `exec` starts with an empty directory when `input` is omitted. Arguments
  are literal. Host commands get `PATH`, private `HOME` and `TMPDIR` paths
  and variables declared in `env`.
- List relative `outputs` to capture files or directories as one tree. Omit
  `outputs` for a check. A nonzero exit or missing output fails the step.
  Use `--timeout 30m` for long builds; the default run budget is 30 seconds
  per execution turn.

## Reuse unchanged builds

Repeat `nebula run` with the same `--artifacts` directory. Look for
two `cache hit` messages on stderr. Both executable checks still run.
This works with or without SQLite.

Caching is opt-in for standalone, output-producing host `exec` calls. Use
`cache: {}` only when the declared inputs determine every output. Nebula
fingerprints `argv[0]` automatically. Here `make` calls `cc`, so the helper
lists `tools: ["cc"]`. Set `cache.version` to identify other dependencies
such as an SDK or system headers, and update it when they change. Leave
`cache` off for side effects or dependencies you can't pin.

- The key includes the pipeline directory, platform, `PATH`, input tree,
  arguments, `env`, outputs, tools and version. Changing file contents or
  executable bits changes the snapshot. Touching a file alone preserves it.
- Containers, file bindings and a custom `PATH` bypass the build cache.
  `serve`, agents and `rerun` also bypass this index. `--no-cache` skips
  index reads and writes for new commands. To discard just the index,
  remove the store's `cache` directory while idle.
- Add `--db "$work/builds.db" --id build-1` to a new run, then use
  `nebula inspect --db "$work/builds.db" --id build-1` to see `hit`, `miss`
  or `bypass`, the key when available, and reasons for misses or bypasses.
  Use fresh IDs for new builds. `resume` verifies recorded artifacts and
  reuses recorded outcomes independently of the cache.

## Choose a source directory

`--allow-read DIR` sets the root for `snapshot(path)` on the local runner
or coordinator. There's no default. All projects on a coordinator share
this grant. Keep databases and secrets outside that root. The grant
doesn't limit host commands run with `--allow-exec`.

The [hello pipeline](../../examples/hello.ts) declares
`source: input.string({ default: "hello" })` and calls `snapshot(source)`.
Set `source` in the dashboard form or pass it as JSON. This input selects
a directory within the grant:

```sh
nebula run --allow-read examples --allow-exec --artifacts ./objects \
  --input '{"source":"hello"}' examples/hello.ts
```

The contents of `examples/hello` become the tree root, so `make` finds
`Makefile` in its working directory. Use a clean, slash-separated relative path
like `apps/web`, or `.` for the whole grant. Absolute paths, `..`, `./dir`,
backslashes, colons and symlinks are rejected. Snapshots preserve regular files,
executable bits and empty directories.

## Keep intermediate files between commands

Use `workspace` when several steps need the same writable directory.
Here `make` writes `config.h`, an object file and a binary. The test
sees all three; the pipeline keeps just the binary.

```ts
import { pipeline } from "@nebula/sdk"
import { snapshot, workspace } from "@nebula/sdk/build"

export default pipeline("checked-binary", () =>
  workspace(snapshot("."), async ws => {
    await ws.exec("build", ["make", "MODE=release"])
    await ws.exec("check", ["./bin/hello", "release"])
    return ws.snapshot(["bin/hello"])
  })
)
```

`snapshot(".")` reads the granted directory. `ws.snapshot(paths)` captures files
inside the workspace. Each `ws.exec` has its own logs, timing and outcome.
Await operations in order: overlapping operations fail. Keep `ws` and its
tasks inside the callback. Use separate `exec` calls for cacheable work.

The [multi-stage example](../../examples/workspace.ts) shares one snapshot
between two workspaces. Each configures, compiles, links and tests its own
copy. Only the source and two final binaries enter the store.

```sh
nebula run --allow-exec --allow-read examples/hello \
  --artifacts "$work/objects" --jobs 2 examples/workspace.ts
```

The first operation creates the copy. The runner removes it on success,
failure or cancellation. **Return a snapshot and close the workspace before
a durable wait.** Suspension with a live copy is rejected. If a crash loses
the copy, `resume` stops; start a new run with a fresh ID. Completed scopes
replay from recorded results. See [Durability and replay](../concepts/durability-and-replay.md).

## Pin a toolchain

For a container build, specify an `environment` on `exec` or in the third
argument to `workspace`. The image supplies `make` and the compiler.

```ts
import { environment, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"

const builder = environment("builder", { image: "gcc:15" })

export default pipeline("release", () =>
  exec("compile", {
    environment: builder,
    input: snapshot("."),
    argv: ["make", "MODE=release"],
    outputs: ["bin/hello"],
  })
)
```

A tag resolves once per name per run. Nebula prefers a matching installed
image with a repository digest, then registry metadata on a miss. Publish
local-only images first. To keep the same image across runs, use
`repository@sha256:…` as in [environments.ts](../../examples/environments.ts).
`requires.arch` selects the architecture on first use; the default is the
coordinator's or standalone host's architecture. Give each image and
platform its own environment name.

Try the [pinned workspace example](../../examples/isolated.ts) on Linux with
local Docker. For Podman, use `--container-runtime podman`.

```sh
nebula env list examples/isolated.ts
nebula env inspect builder examples/environments.ts
nebula env check --container-runtime docker examples/isolated.ts
nebula run --container-runtime docker --allow-read examples/hello \
  --artifacts "$work/objects" --db "$work/builds.db" --id isolated-1 examples/isolated.ts
nebula inspect --db "$work/builds.db" --id isolated-1
```

`env list` and `env inspect` evaluate module-level declarations. The default
entry is `environments.ts`. Environments declared inside a pipeline appear at
run time. `env check` also resolves images and pulls missing layers locally
without starting a container. Run inspection and the dashboard show the
request, pin, platform, network, worker and any override. Retries and recovery
reuse the pin. Completed replay verifies artifacts without calling the runtime.

### Container permissions

- Each command starts a fresh container. Within a workspace, all operations
  stay on one worker with the same pin. Only `/workspace` persists between
  commands. The root is read-only, `/tmp` is temporary, capabilities are
  dropped and new privileges are disabled. The image must support a numeric
  non-root user and literal `argv`; Nebula clears its entrypoint. Use identifier
  keys and single-line values in `env`.
- `network` defaults to `"none"`. To enable networking, request
  `network: "bridge"` and grant `--allow-container-network`. Registry pulls
  use the operator's configuration independently of the command network.
- CPU is capped at the requested amount (minimum for elastic requests,
  one core by default). An explicit memory request also sets a limit.
  Disk is a placement reservation. Use trusted code, images and workers:
  containers share the runtime and kernel.
- For [distributed execution](../operations/distributed-execution.md), grant
  the runtime and any bridge access on both coordinator and eligible workers.
  With `--no-local-exec` and explicit digests, only workers need a local
  runtime. Tag resolution needs the runtime CLI on the coordinator.

### Try the same pipeline on the host

With local `make` and `cc`, explicitly replace the named environment.
`--allow-exec` grants host access; repeat `--environment NAME=host` for
each replacement.

```sh
nebula run --allow-exec --environment builder=host \
  --allow-read examples/hello --artifacts "$work/objects" examples/isolated.ts
```

For a [Node test](testing.md), mock `exec` and replace the environment for
one simulation. This example imports the builder from the repository root:

```ts
import { exec } from "@nebula/sdk/build"
import { local, mock, simulate } from "@nebula/sdk/testing"
import { builder } from "./examples/environments.ts"

const task = exec("check", { environment: builder, argv: ["cc", "--version"] })
const result = await simulate(task, {
  environments: [builder.replaceWith(local())],
  overrides: [mock(exec, undefined)],
})
const [call] = result.calls(exec)
// call.requestedEnvironment?.name === "builder"
// call.effectiveEnvironment === local()
```

`replaceWith` also accepts another declared environment. The mock receives
both environments in its final `info` argument. No process starts.
