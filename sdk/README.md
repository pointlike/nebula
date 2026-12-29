# @nebula/sdk

Define TypeScript pipelines, test them in Node.js and send events to
Nebula. The CLI embeds the orchestration runtime. For editor types and
tests, use Node.js 22.18+ and the SDK tarball from the same CLI build.
The v0.1.0 API is in early development.

In an ESM project (`"type": "module"` in `package.json`), install the
tarball as a development dependency:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
```

## Run a pipeline

Save this as `build.ts`:

```ts
import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("build", async ({ revision, debug }) => {
  const modes = debug ? ["release", "debug"] : ["release"]
  await log(`Build ${revision} in ${modes.join(" and ")} mode`)
  return { revision, modes }
}, {
  title: "Plan a build",
  inputs: {
    revision: input.string({ default: "main", minLength: 1 }),
    debug: input.boolean({ default: false }),
  },
})
```

With `nebula` on your `PATH`:

```sh
nebula check build.ts
nebula run build.ts
nebula run --input '{"revision":"v1","debug":true}' build.ts
```

The result lists the revision and planned build modes. The CLI passes
one JSON input to the default export. Pipeline code runs in a restricted
VM. Use steps for I/O, static relative imports with `.ts` or `.js`
extensions for local helpers and a separate TypeScript check for types.

## Testing pipelines

Save this as `build.test.ts` beside `build.ts`, then run
`node --test build.test.ts`:

```ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { log } from "@nebula/sdk/steps"
import { assertCalls, mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"

test("debug adds a second build without dropping release", async () => {
  const result = await simulate(build({ revision: "v1", debug: true }), {
    overrides: [mock(log, undefined)],
  })

  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { revision: "v1", modes: ["release", "debug"] })
  assertCalls(result, log, [["Build v1 in release and debug mode"]])
})
```

`simulate` runs your pipeline in Node with isolated mocks. Missing mocks
fail the simulation. Supply a value, `Error` or callback receiving the
resolved arguments followed by metadata. `result.calls(ref)` lists
physical attempts in dispatch order. `result.trace` shows logical
invocations and dependencies. A failed result exposes `result.error`.

`mockSequence` consumes one fixture per attempt and repeats the last.
`mockSet` combines overrides; later entries win. A virtual clock advances
through `sleep` and retry delays. Use `elapsedMs` to check timing, `runId`
for repeatable jitter and `cancelAt: "500ms"` to test cancellation.

## Compose tasks

- Calling a step or pipeline creates a lazy `Task<T>`. Await it, return it,
  or pass it directly to another task. Reuse a handle to share one call.
  Resolve nested tasks with `await` or `all` before serializing a payload.
- Call `build()` inline to share the current run. `child(build)` creates
  a separate run of a module-level declaration. Direct task arguments
  resolve in the parent. Pass JSON values and immutable artifact references.
  Trailing `undefined` arguments are omitted; an earlier `undefined` fails.
  `null` stays explicit. A child returning `undefined` delivers `null`.
- `simulate` runs real child orchestration with your mocks. Replace a child
  with `mockChild(build, { revision: "main", modes: ["release"] })`. Inspect
  `result.calls(build)` or use `assertChildRuns(result, build, 1)`.
  For optional or rest parameters, use a tuple callback such as
  `mockChild(greet, { withArgs: ([name = "world"], info) => name })`.

### Named parallel results and step errors

`all` and `settled` join objects or arrays of tasks, recording a dependency
on every branch for selective reruns. `all` waits for every branch before
throwing `AggregateError` on failure. `settled` preserves individual outcomes:

```ts
import { isStepError, pipeline, settled } from "@nebula/sdk"
import { snapshot } from "@nebula/sdk/build"

export default pipeline("inspect", async () => {
  const { tree } = await settled({ tree: snapshot(".") })
  if (tree.status === "failed") {
    if (!isStepError(tree.error)) throw tree.error
    const { step, kind, attempt } = tree.error
    return { step, kind, attempt }
  }
  return tree.value
})
```

Save as `inspect.ts`. With a source directory named `src`, run
`nebula run --allow-read src --artifacts objects inspect.ts`.
`snapshot(".")` captures all of `src`. Use `snapshot("lib")` to capture
just the contents of `src/lib`. There's no default read grant.

`isStepError` also narrows caught errors. Check `kind` and optional `exitCode`.
`attempt` is the last attempt number, or zero if none started. A failed
child reports a separate run failure to its parent.

For longer lists use `map(items, { concurrency: 4 }, item => log(item))`.
`map` stops taking new items on failure. `mapSettled` continues and returns
`{ status: "passed", value }` or `{ status: "failed", error }` in input
order. Both pass the item and index to the callback.

### Typed inputs and execution limits

`pipeline<I, O>` takes a single input, including an array or tuple.
Use `void` for zero arguments. For positional arguments annotate the body
parameters or use `pipeline<(name: string, count: number) => string>`.
`step` accepts fixed-arity signatures or `step<Input, Output>(name)`.

An `inputs` schema validates data before the body runs. Use `input.string`,
`input.boolean`, `input.number`, `input.integer`, `input.enum`, `input.array` or `input.object`.
Defaults apply recursively. Use `optional: true` to allow a missing field.
`jobs` caps simultaneous attempts. Pipeline `timeout` includes queueing;
step `timeout` starts at authorization. `queueTimeout` limits the wait.

```ts
import { step } from "@nebula/sdk"

// Reference an installed handler by its registry name.
const lookup = step<string, string>("ci.lookup", {
  timeout: "5s", queueTimeout: "2s",
  retry: { attempts: 3, delay: "1s", jitter: true, when: { kinds: ["handler"] } },
})
```

`step`, `extension` and `exec` accept this retry policy.
`attempts` includes the first call. For process exits use
`when: { exitCodes: [75] }`. Mock that failure by throwing
`Object.assign(Error("busy"), { exitCode: 75 })`. An unknown outcome after
a crash stops execution by default. `recovery: "repeat"` permits one
replacement attempt across restarts. Enable it only for safe-to-repeat
operations or when the service deduplicates by idempotency key. Named
runs supply `idempotencyKey` to process handlers and `NEBULA_IDEMPOTENCY_KEY`
to `exec` commands without a cache declaration.

## Test a nested build directly

Test both an inner pipeline and its caller with the same fixtures.
`artifact(digest, size = 0)` creates a tree reference without reading files.

```ts
import { pipeline } from "@nebula/sdk"
import { exec, snapshot, workspace, type Artifact } from "@nebula/sdk/build"
import {
  artifact, assertCalls, assertDependsOn, mockBuild, mockSet, mockWorkspace, simulate, type Fixture,
} from "@nebula/sdk/testing"

const compile = pipeline("compile", (input: Artifact) =>
  exec("build", { input, argv: ["make"], outputs: ["bin"] }))
const release = pipeline("release", () => workspace(compile(snapshot("src")), async ws => {
  await ws.exec("package", ["make", "package"])
  return ws.snapshot(["dist"])
}))

const source = artifact("source", 100)
const build: Fixture<typeof exec> = ({ input }) => artifact(`${input?.digest}:bin`)
const overrides = mockSet(
  mockBuild({ snapshot: source, exec: { build } }),
  mockWorkspace({ exec: { package: undefined }, snapshot: artifact("dist") }),
)
const unit = await simulate(compile(source), { overrides })
if (unit.status === "failed") throw unit.error
assertCalls(unit, exec, [[{ input: source, argv: ["make"], outputs: ["bin"] }]])

const result = await simulate(release(), { overrides })
if (result.status === "failed") throw result.error
assertCalls(result, snapshot, [["src"]])
assertDependsOn(result, compile, snapshot, "data")
assertCalls(result, workspace.snapshot, [[{ input: unit.output, paths: ["dist"] }]])
```

`mockBuild` and `mockWorkspace` match command names separately. Unknown
commands fail unless you set `defaultExec`. Commands declaring `outputs`
need a tree; use `undefined` for success without output. `Fixture<typeof ref>`
types reusable callbacks. `assertDependsOn` checks a direct edge, matching
inline pipelines by name. Pass a trace row to select one invocation.

### Reuse a regression fixture from `nebula dev`

Add this to the nested build example, or pass `fixtureMocks` a parsed
fixture file from the debugger:

```ts
import { fixtureMocks, type FixtureFile } from "@nebula/sdk/testing"

const data = {
  steps: {
    snapshot: [{ output: artifact("source") }, { output: artifact("dist") }],
    build: { output: artifact("bin") },
    package: { output: null },
  },
} satisfies FixtureFile
const replay = await simulate(release(), { overrides: fixtureMocks(data) })
if (replay.status === "failed") throw replay.error
```

`fixtureMocks` converts only `steps`. Pass input to the pipeline, `signals`
to `simulate` and child responses to `mockChild`. Display names take
precedence over handlers; both snapshots above display as `snapshot`.
A reply supplies `output` or a nonempty `error` with optional `exitCode`.
Single replies repeat. Arrays are finite and each attempt consumes one
reply. Exhausted sequences and `{ missing: true }` placeholders fail the test.

## Request secret and resource files

Use operator-granted logical names. Each environment variable holds a path
to a file supplied for the attempt. The versioned resource type must match
the grant.

```ts
import { resource, secret, step } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"

const config = secret("npm-config")
const registry = resource("releases", "oci.registry/v1")
const publish = step<string, string>("ci.publish", {
  secretFiles: { NPM_CONFIG_USERCONFIG: config },
  resourceFiles: { REGISTRY: registry },
})

const result = await simulate(publish("v1"), {
  bindings: [config, registry],
  overrides: [mock(publish, "receipt")],
})
if (result.status === "failed") throw result.error
console.log(result.calls(publish)[0].bindings)
```

This Node test exposes only logical requests (`env`, `name`, optional
`type`). Omit `bindings` to allow all requests or use `[]` to deny all.
File requests work on namespaced steps, `extension` and host or container
`exec`. Keep references out of JSON arguments, results and mutable workspaces.

## Publish a typed extension reference

For a handler taking one JSON value, use synchronous decoders. In
`index.ts` of a helper package:

```ts
import { extension } from "@nebula/sdk"

function text(value: unknown) {
  if (typeof value !== "string" || !value.trim()) throw TypeError("Expected text")
  return value.trim()
}

export const deploy = extension<string, string, { id: string }>("acme.deploy", {
  input: text,
  output: raw => text((raw as { id?: unknown } | null)?.id),
})
```

`input` validates and normalizes before scheduling. `output` runs after
a successful handler response. Throwing there rejects the task without
retrying the recorded effect. Both decoders run again on replay; keep them
deterministic. The third type describes the raw response for mocks and call
records. Two explicit types assume the raw and decoded results match.

Compile to ESM with declarations. Give the pure entry a `nebula` export
and use the SDK as a peer so Node tests share a single task resolver:

```json
{
  "name": "@acme/release",
  "version": "1.0.0",
  "type": "module",
  "files": ["dist"],
  "peerDependencies": { "@nebula/sdk": "0.1.0" },
  "exports": {
    ".": {
      "types": "./dist/index.d.ts",
      "nebula": "./dist/index.js",
      "default": "./dist/index.js"
    }
  }
}
```

With TypeScript and the matching SDK installed in the helper project,
run `npx tsc --strict --module NodeNext --target ES2021 --declaration --outDir dist index.ts`
and `npm pack`. Install the resulting tarball in the consuming project.
The operator separately installs and grants the handler. Test the reference
in Node with a raw reply:

```ts
import assert from "node:assert/strict"
import { assertCalls, mock, simulate } from "@nebula/sdk/testing"
import { deploy } from "@acme/release"

const result = await simulate(deploy(" v42 "), {
  overrides: [mock(deploy, { id: "api-v42" })],
})
assert.equal(result.status, "passed")
assert.equal(result.output, "api-v42")
assertCalls(result, deploy, [["v42"]])
```

Use `mock("acme.deploy", { id: 42 })` to test a malformed reply. In a
fleet study for a pipeline that passes its revision to `deploy`, model
the raw handler in the flow fixture:

```json
{
  "input": "v42",
  "steps": { "acme.deploy": { "duration": "30s", "output": { "id": "api-v42" } } }
}
```

## Other entry points

- `@nebula/sdk/events` provides `signal` and `run.id`. Use
  `@nebula/sdk/telemetry` for progress, metrics and structured logs.
- Define sources and triggers in `nebula.ts` with `@nebula/sdk/project`.
  Keep `@nebula/sdk/connector` (external producers) and `@nebula/sdk/testing`
  in Node programs.

### Administrative declarations

Use a separate file for coordinator resources:

```ts
// nebula.admin.ts
import { defineAdmin, queue, pool } from "@nebula/sdk/admin"

const ci = queue("ci", { weight: 3, maxConcurrentRuns: 6 })
const builders = pool("builders", { maxAgents: 8 })
export default defineAdmin({
  queues: [ci], pools: [builders],
  projects: { shop: { defaultQueue: ci, allowedPools: [builders] } },
})
```

Run `nebula admin check nebula.admin.ts`, then
`nebula admin plan nebula.admin.ts --out plan.json`. Review the plan before
`nebula admin apply plan.json`. Workers still need to register and execution
identities need access to the pool.

### Study a fleet

```ts
// peak.ts
import { scenario } from "@nebula/sdk/simulation"

export default scenario({
  frequency: 2,
  sweep: [0.5, 1, 1.5],
  nMinusOne: true,
  expectations: { p95Duration: "<30m", indeterminateRuns: 0 },
})
```

Run `nebula simulate --workload week.json peak.ts` with a saved
`nebula simulate capture` workload. Scenario times use duration strings,
resource overrides use millicores and bytes, and retry delays use milliseconds.
For a one-second delay, set `retry: { attempts: 2, delayMs: 1000 }`.
An explicit `maxDelayMs: 0` makes retries immediate.
