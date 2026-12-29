# Pipelines and tasks

[Documentation](../README.md) · [First pipeline](../getting-started/first-pipeline.md) · [SDK reference](../reference/sdk.md)

A pipeline is a TypeScript function that decides which work to run. A step
asks a registered handler to do that work. Calling either returns a **task**:
a handle you can await, return, or pass to another task.

## Share one task between two branches

From the repository root, try the [manifest example](../../examples/manifest.ts):

```sh
nebula run --input '{"version":"2.1"}' examples/manifest.ts
```

The pipeline plans filenames for Linux and macOS. Both use the same release tag.

```ts
import { all, input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

const tag = pipeline("tag", (version: string) => `v${version}`)
const archive = pipeline("archive", async (tag: string, arch: string) => {
  const file = `app-${tag}-${arch}.tar.gz`
  await log(`Planned ${file}`)
  return file
})

export default pipeline("manifest", async ({ version }) => {
  const release = tag(version)
  const files = await all({ linux: archive(release, "linux-x64"), mac: archive(release, "mac-arm64") })
  await log("Manifest ready")
  return files
}, {
  inputs: { version: input.string({ default: "1.0", pattern: "^[0-9]+\\.[0-9]+$" }) },
})
```

1. `tag(version)` creates a lazy `Task<string>`. An unused task never runs.
2. Both `archive` calls take `release` as a direct argument. Nebula evaluates
   that task once and passes its result, `"v2.1"`, to both calls.
3. `await all(...)` requests both branches together. Their log messages
   can arrive in either order. The keys `linux` and `mac` identify the results.
4. The final `log` waits for both branches to finish. Await steps with
   side effects even when you discard their return values.

Only **direct arguments** resolve automatically. To put tasks inside a JSON
result or payload, resolve them first: `return all({ release })` works.
Returning `{ release }` fails at serialization.

## Collect failures in parallel

| Use | Result | If a branch fails |
| --- | --- | --- |
| `all(tasks)` | Values by array position or object key | Waits for every branch, then throws `AggregateError` |
| `settled(tasks)` | One outcome per position or key | Waits for every branch and keeps its error |
| `map(items, { concurrency: 4 }, fn)` | Values in input order | Stops taking new items and rejects |
| `mapSettled(items, { concurrency: 4 }, fn)` | Outcomes in input order | Keeps processing items up to the limit |

`all` and `settled` create lazy joins with independently inferred field
types. `map` and `mapSettled` start processing when called and return
promises. Both pass `(item, index)`; wrap a one-argument step in a callback.
For example, save this as `messages.ts`:

```ts
import { mapSettled, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("messages", async (texts: string[]) => {
  const results = await mapSettled(texts, { concurrency: 4 }, text => log(text))
  return results.map(r => r.status === "passed"
    ? { logged: true }
    : { failure: String(r.error) })
})
```

```sh
nebula run --input '["one","two"]' messages.ts
```

A failed outcome carries `error: unknown`. Convert it to JSON before
returning it. Canceling the run stops the collection.

Awaiting a join or a completed collection records a dependency on every
branch. Reading an earlier shared task again preserves that dependency.
A [selective rerun](durability-and-replay.md#rerun-a-pipeline) of either
archive's log step also reruns the final message. Independent items can be
reused even if they shared a worker slot.

Native `Promise.all` can reject early and misses the recorded join.
`nebula check` warns about recognized task arrays in Promise combinators.
`Promise.race` leaves the other branches running. A successful run waits
for dispatched work, including children and retries; returning with new,
unjoined requests fails the run.

## Compose pipelines across files

Export a pipeline from a helper and call it like a function. In
[build.ts](../../examples/build.ts), the [compile helper](../../examples/compile.ts)
takes two arguments and shares the same source snapshot across both builds:

```ts
import { all, pipeline } from "@nebula/sdk"
import { snapshot } from "@nebula/sdk/build"
import { buildAndCheck } from "./compile.ts"

export default pipeline("build", async () => {
  const tree = snapshot(".")
  const [debug, release] = await all([
    buildAndCheck(tree, "debug"),
    buildAndCheck(tree, "release"),
  ])
  return { debug, release }
})
```

Each check can start as soon as its own binary is ready. Both calls share
the current run's history and limits. See [Builds](../guides/builds.md) for setup.

Use static relative imports with explicit `.ts` or `.js` extensions.
`--module-root .` makes helpers under the current directory available;
`--allow-read DIR` separately sets the root for `snapshot(path)`. To share code
across projects, [package a helper](../reference/sdk.md#distribute-a-pipeline-helper).

## When to use child runs

Use `child(compile, source, target)` when each target needs separate logs,
history, scheduling or recovery. A direct `compile(source, target)` call
keeps the work in the current run. Both are lazy. Reusing one child task
shares one invocation.

The [matrix example](../../examples/matrix.ts) uses
`map(targets, { concurrency: 2 }, target => child(compile, source, target))`.
With Clang and `readelf` installed, run the trusted example with a fresh ID:

```sh
nebula run --db matrix.db --id release-42 --allow-exec \
  --artifacts matrix-objects --allow-read examples/matrix examples/matrix.ts
nebula inspect --tree --db matrix.db --id release-42
```

- **Declare the target at module scope** in the same bundle. Imported
  pipelines work without a catalog entry. Direct task arguments resolve
  in the parent. Send JSON and immutable artifact references across the
  boundary. Mutable workspaces stay in their own scope.
- **Preserve defaults.** Trailing `undefined` arguments are omitted.
  An `undefined` before a supplied value fails. Explicit `null` passes
  through. A child returning `undefined` delivers `null`.
- **Address the right run.** With a named parent, each child has a stable
  ID, a fresh VM and its own signal inbox. Send [signals](../guides/signals-and-events.md)
  to the waiting run. For standalone recovery, resume the root with its
  original input and grants. An unnamed run keeps the tree in memory.
- **Account for limits.** Standalone children share the tree's worker
  slots, resource limits and step concurrency groups. Waiting for a child
  uses no worker slot, so `--jobs 1` works. Nesting is limited to 32 child
  levels. On a coordinator each child gets its own queue, priority and run
  group, with the parent's pinned code, identity and permissions. A suspended
  parent releases its VM and admission slot.
- **Handle failure in the parent.** Step retries stay in the child.
  A failed child rejects its task; catch it or use `settled` or
  `mapSettled`. Parent failure or cancellation stops outstanding descendants.
  Child runs don't fire completion triggers.

### Find a waiting child

Open **Lineage** in the dashboard or follow `waits` in `inspect --tree`.
`pendingChildren` counts all pages. `childReady` means a result can be
delivered. `wakeAt` is the recorded deadline in Unix microseconds; a
receipt can wake the run earlier. `signals` shows up to eight waits
without payloads. For `moreSignals` or an `indeterminate` dispatch at the
end of the journal, inspect that run without `--tree` to see the full history.

The tree expands eight levels, 100 siblings per page and 500 descendants.
Pass `--after` with the returned `next` cursor or inspect a subtree by ID.
`GET /api/lineage?id=release-42` returns one generation with `after` and
`limit` pagination. Trigger and artifact links show related runs outside
the parent-child relationship.
