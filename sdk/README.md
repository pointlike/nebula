# @nebula/sdk

Write pipelines with lazy tasks and native `await`. The Nebula binary
includes the orchestration runtime. Install the matching SDK for editor
types, tests and external event producers.

```ts
// build.ts
import { pipeline } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"

export default pipeline("build", () => sha256("hello"))
```

```sh
nebula check build.ts
nebula run build.ts
```

### Administrative declarations

Use a separate `.ts` or `.js` entry for shared resources:

```ts
// nebula.admin.ts
import { defineAdmin, queue, pool } from "@nebula/sdk/admin"

const ci = queue("ci", { weight: 3, maxConcurrentRuns: 6 })
const builders = pool("builders", { maxAgents: 8 })

export default defineAdmin({
  queues: [ci],
  pools: [builders],
  projects: { shop: { defaultQueue: ci, allowedPools: [builders] } },
})
```

Run `nebula admin check nebula.admin.ts`, then
`nebula admin plan nebula.admin.ts --out plan.json`. Apply the reviewed
data with `nebula admin apply plan.json`. Publishing workflows never
changes administrative resources. A pool reference limits placement;
workers still need to register and execution identities need access.

### Testing pipelines

Tests run in Node.js 22.18+ and can use any test runner:

```ts
// build.test.ts
import { test } from "node:test"
import { sha256 } from "@nebula/sdk/steps"
import { assertCalls, mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"

test("hashes the input once", async () => {
  const result = await simulate(build(), { overrides: [mock(sha256, "digest")] })
  if (result.status === "failed") throw result.error
  assertCalls(result, sha256, [["hello"]])
})
```

Call a pipeline directly to compose it in the current run. `child(build)`
creates a lazy task for a separate run of a module-level declaration.
Direct task arguments resolve in the parent. Pass JSON values and artifact
references across the boundary. An `undefined` child result arrives as
`null`. Resolve nested tasks with `await` or `all({ digest: sha256(text) })`
before serializing a result or an argument. `settled([a, b])` and
`mapSettled(items, { concurrency: 4 }, fn)` preserve input order and return
`{ status: "passed", value }` or `{ status: "failed", error }`.
Both `map` and `mapSettled` pass an item and index. Wrap one-argument
steps in a callback such as `item => sha256(item)`.

`pipeline<I, O>` takes a single input, even when `I` is an array or tuple.
Use `pipeline<void, O>` for no input. To migrate a positional argument
tuple, annotate the body parameters or supply the function signature,
for example `pipeline<(name: string, count: number) => string>`.

`simulate` runs the child with the same leaf mocks by default. To isolate
the parent, use `mockChild(build, "digest")` from `/testing`. Inspect
`result.calls(build)` or check `assertChildRuns(result, build, 1)`.
Child calls omit trailing `undefined` so default parameters apply, reject
`undefined` before a supplied value, and preserve explicit `null`.
For optional, defaulted or rest arguments, replace positional mocks with
`mockChild(greet, { withArgs: ([name = "world"], info) => name })`.
This keeps metadata separate even when the argument tuple is empty.

### Named parallel results and step errors

Give `all` or `settled` an object of tasks to keep their names and types.
Both joins are lazy. `all` waits for every task and throws an `AggregateError`
if any fail. With `settled`, inspect each result independently:

```ts
import { all, isStepError, pipeline, settled } from "@nebula/sdk"
import { lineCount, readText, sha256 } from "@nebula/sdk/steps"

export default pipeline("inspect", async () => {
  const { file } = await settled({ file: readText() })
  if (file.status === "failed") {
    if (!isStepError(file.error)) throw file.error
    const { step, kind, attempt } = file.error
    return { step, kind, attempt }
  }
  return all({ digest: sha256(file.value), lines: lineCount(file.value) })
})
```

`isStepError` also narrows a `catch` variable to `StepError`. Check
`error.kind` and the optional `error.exitCode` instead of parsing messages.
`error.step` is the step name and `error.attempt` is the final attempt
number (zero if it never started). Convert errors to plain JSON fields
before returning them. A `StepError` propagates through inline calls;
`child()` reports a run failure instead. Use `all` or `settled` to record
the dependency on every branch for selective reruns. Reading a shared
task again after the join preserves that dependency.

### Typed inputs and execution limits

```ts
import { all, input, pipeline, step } from "@nebula/sdk"

const check = step<string, boolean>("check", {
  timeout: "5s", queueTimeout: "2s",
  retry: { attempts: 3, delay: "1s", jitter: true, when: { kinds: ["handler"] } },
})
export default pipeline("checks", ({ targets }) => all(targets.map(t => check(t.name))), {
  jobs: 2, timeout: "1m", queueTimeout: "10s",
  inputs: {
    targets: input.array(input.object({
      name: input.string({ label: "Target", pattern: "^[a-z]+$", example: "linux" }),
    }), { minItems: 1 }),
    notes: input.string({ multiline: true, optional: true }),
  },
})
```

Use `input.integer` for safe whole numbers, `minLength` and `maxLength`
for string lengths, and `minItems` and `maxItems` for array sizes. Defaults
apply recursively before the body runs. A pipeline queue name starts with
an ASCII letter or digit and allows letters, digits, `.`, `_` and `-`
up to 100 characters total. `jobs` caps simultaneous attempts;
pipeline `timeout` includes queueing, while a step's own `timeout` starts
at authorization. `exec` supports the same limits and retry options.
Use `when: { exitCodes: [75] }` to select specific process exits. In tests,
throw `Object.assign(new Error("busy"), { exitCode: 75 })` from a mock to
model that exit. `simulate` advances retry delays in virtual time and uses
`runId` for repeatable jitter.

### Test a nested build directly

Use the same fixtures for an inner pipeline and its caller. The command
names in `mockBuild` and `mockWorkspace` belong to separate handlers.

```ts
import { pipeline } from "@nebula/sdk"
import { exec, snapshot, workspace, type Artifact } from "@nebula/sdk/build"
import {
  artifact, assertCalls, assertDependsOn, mockBuild, mockSet, mockWorkspace, simulate, type Fixture,
} from "@nebula/sdk/testing"

const compile = pipeline("compile", (input: Artifact) =>
  exec("build", { input, argv: ["make"], outputs: ["bin"] }))
const release = pipeline("release", () => workspace(compile(snapshot()), async ws => {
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
assertDependsOn(result, compile, snapshot, "data")
assertCalls(result, workspace.snapshot, [[{ input: unit.output, paths: ["dist"] }]])
```

`artifact(digest, size = 0)` creates a test reference without reading files.
Use `undefined` for a successful command with no output. Unknown commands
fail unless you supply `defaultExec` explicitly. For example,
`mockBuild({ defaultExec: artifact("out") })` returns that tree only when
`outputs` is declared. A command requesting outputs must receive a tree.
`mockSet` lets you replace one named command while keeping the rest.

`Fixture<typeof stepRef>` types a reusable value, error or callback for
`mock` and `mockSequence`; `Fixture<typeof compile>` does the same for
`mockChild`. `assertDependsOn` matches inline pipelines by name. Pass a
trace row to select one invocation. When arguments differ, `assertCalls`
and `assertChildRuns` report the first differing path (e.g. `args[0].argv[1]`)
and the assertion site.

### Reuse a regression fixture from `nebula dev`

Pass the parsed file to `fixtureMocks`. Replace exported `{ "missing": true }`
placeholders with test values before exercising those steps.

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

`fixtureMocks` reads only `steps`. Pass `input` to the pipeline yourself;
use `signals` in the simulation options and `mockChild` for child responses.
Steps match by display name first, then handler (e.g. `workspace.exec`).
Here both snapshots display as `snapshot`. Each reply has one field:
`output` (including `null`), `error` (a nonempty message), or `missing: true`.
A single reply repeats. A nonempty array is **finite**, unlike `mockSequence`:
each dispatch, including retries, consumes a reply for that key. Each run
starts fresh. Missing or exhausted replies fail the simulation.

### Study a fleet

For a fleet study, default-export a scenario in its own local module:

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

Run `nebula simulate peak.ts --workload week.json` against a saved
`nebula simulate capture` workload. Scenario times use duration strings.
Resource overrides use millicores and bytes. Use `--json` for CI reports.
Step retry overrides use milliseconds. For a one-second delay, specify
`retry: { attempts: 2, delayMs: 1000 }`. A `maxDelayMs` of zero overrides
that delay and retries immediately.

Use `/build` for artifacts and commands, `/events` for durable signals,
`/telemetry` for observations, and `/project` for sources and triggers in
`nebula.ts`. Keep `/testing` and `/connector` in Node programs. Pipeline
code runs in a restricted VM with no Node APIs; only steps perform I/O.

## Request secret and resource files

Use logical names granted by the operator. Each environment variable below
holds a path to a file supplied to the process for that attempt.

```ts
import { pipeline, resource, secret } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"

const config = secret("npm-config")
const registry = resource("releases", "oci.registry/v1")
export default pipeline("release", () => exec("publish", {
  argv: ["npm", "publish"],
  secretFiles: { NPM_CONFIG_USERCONFIG: config },
  resourceFiles: { REGISTRY: registry },
}))
```

The same options work with container `exec`, `extension` and namespaced
`step` declarations such as `step("ci.publish", options)`. Mutable workspaces
do not accept them. Keep references out of arguments and results: they
cannot be serialized. A resource's type, including its version, must match
the grant.

In Node, `simulate` passes only logical requests to mocks. Inspect
`info.bindings` in the mock or `result.calls(exec)[0].bindings` afterward.
Each request has `env`, `name` and, for resources, `type`. To test missing
grants, set `bindings: [config, registry]` in the simulation options and
remove one reference. Omitting `bindings` allows all requests; `[]` allows none.

## Publish a typed extension reference

Use `extension` when a handler takes one JSON value and you want runtime
validation. The decoders infer the argument and result types. For a known
fixed-arity signature, `step<(service: string, revision: string) => string>("acme.tag")`
also works. Both refer to a logical handler name. The operator installs and
grants the handler and pins its version and digest. Importing the package
gives pipeline code no I/O access.

```ts
// index.ts in @acme/release
import { extension } from "@nebula/sdk"

function field(data: unknown, key: string) {
  const value = (data as Record<string, unknown> | null)?.[key]
  if (typeof value !== "string" || !value.trim()) throw new TypeError(`Expected ${key}`)
  return value.trim()
}

export const deploy = extension("acme.deploy", {
  input: value => ({ service: field(value, "service"), revision: field(value, "revision") }),
  output: value => ({ id: field(value, "id") }),
  concurrency: { group: ({ service }) => `deploy:${service}`, limit: 1 },
})
```

Calling `deploy` creates one lazy step. Its input can also be a task.
On demand, `input` validates the resolved value before scheduling; the group
selector and handler receive the normalized value. Throwing prevents dispatch.
`output` runs after a successful response. If it throws, `await` rejects, but
the recorded handler call stays successful and is never retried for that error.
Keep both decoders synchronous and deterministic: they run again on replay.

`mock`, `mockSequence` and `calls(deploy)[0].output` work with the raw
JSON response. The example infers the decoded task result and leaves the
raw type `unknown`. If the handler returns `{ id: string }` and the task
returns just the ID, declare `extension<Input, string, { id: string }>`
and mock it with `{ id: "svc" }`. Two explicit types
(`extension<Input, Result>`) mean the raw response has the shape of `Result`.

The `nebula` export must point to a pure `.js` or `.ts` file. Here the
package compiles to ESM with declarations and uses the SDK as a peer so
Node tests share the application's task resolver:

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

Install the package in the pipeline project. Use the same callable in the
pipeline and in typed mocks:

```ts
// release.ts
import { pipeline } from "@nebula/sdk"
import { deploy } from "@acme/release"

export default pipeline("release", async (revision: string) => {
  const receipt = await deploy({ service: "api", revision })
  return receipt.id
})
```

```ts
// release.test.ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { assertCalls, mock, simulate } from "@nebula/sdk/testing"
import { deploy } from "@acme/release"
import release from "./release.ts"

test("deploys the API once", async () => {
  const result = await simulate(release("v42"), {
    overrides: [mock(deploy, ({ service, revision }) => ({ id: `${service}-${revision}` }))],
  })
  if (result.status === "failed") throw result.error
  assert.equal(result.output, "api-v42")
  assertCalls(result, deploy, [[{ service: "api", revision: "v42" }]])
})
```

Both decoders run in simulation. To test a malformed reply, mock the raw
handler by name, e.g. `mock("acme.deploy", { id: 42 })`. For a fleet study
with `--flow release.ts --fixtures fixtures.json`, model the handler by
the same name in `fixtures.json`:

```json
{
  "input": "v42",
  "steps": { "acme.deploy": { "duration": "30s", "output": { "id": "api-v42" } } }
}
```
