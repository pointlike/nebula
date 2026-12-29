# Test a pipeline in TypeScript

[Documentation](../README.md) · [SDK reference](../reference/sdk.md) · [Debugging](debugging.md)

Import the pipeline your CLI runs, replace the handlers with mocks, and
use `simulate` to check the output and the work it took to produce it.
The SDK runs your TypeScript directly in Node.js 22.18+ and advances a
virtual clock through sleeps and retries.

## Run a first test

From the Nebula checkout, install the development dependencies and try
the [example tests](../../examples/pipelines.test.ts):

```sh
npm ci
node --test examples/pipelines.test.ts
```

In a `nebula init` project, [install the matching SDK tarball](../getting-started/installation.md)
and run `npm run check` for TypeScript, then `npm test`. The CLI strips
types when bundling. Use `nebula check` for CLI diagnostics and `nebula run`
to exercise VM restrictions, real handlers and recovery. The simulation
helpers also work with Vitest.

## Check the result and the calls

Save this as `examples/manifest.test.ts` in the checkout:

```ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { lineCount, log, readText, sha256 } from "@nebula/sdk/steps"
import { assertCalls, assertDependsOn, mock, simulate } from "@nebula/sdk/testing"
import manifest from "./manifest.ts"

test("the manifest reads one file and hashes its contents", async () => {
  const result = await simulate(manifest({ label: "manual" }), {
    overrides: [
      mock(readText, "one\ntwo"),
      mock(sha256, "fixture"),
      mock(lineCount, 2),
      mock(log, undefined),
    ],
  })

  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { label: "manual", digest: "fixture", lines: 2 })
  assertCalls(result, readText, 1)
  assertCalls(result, sha256, [["one\ntwo"]])
  assertCalls(result, log, [["manual: 2 lines"]])
  assertDependsOn(result, sha256, readText, "data")
})
```

```sh
node --test examples/manifest.test.ts
```

- `mock` accepts a typed value, `Error`, or sync or async callback. Supply
  a mock for every dispatched handler, including built-ins. Use a registry
  name such as `mock("readText", "hello")` for a private reference.
  Callbacks receive resolved arguments followed by metadata such as
  `name`, `id`, `attempt` and `elapsedMs`.
- `simulate` returns `{ status: "passed", output, … }` or
  `{ status: "failed", error, … }`. Check `status` before reading the result.
  `result.calls(ref)` lists physical calls in dispatch order with typed
  `.args` tuples, `.input`, and any output or error. Extension mocks and
  call records use the raw handler response before decoding. Declare
  `extension<Input, Result, Wire>` when decoding changes the shape.
- `result.trace` shows logical invocations, including pipelines, joins and
  blocked steps. A blocked step has no call. `result.logs` and
  `result.measurements` capture SDK telemetry.
- `assertCalls` checks a count or ordered argument tuples. `assertDependsOn`
  checks a direct edge, optionally `"data"` or `"control"`. Pass a call or
  trace row to distinguish repeated invocations. Assertions throw Node
  assertion errors; argument mismatches show the first differing path.

## Reuse mocks and check dependencies

Each simulation starts fresh, so concurrent tests can share a task or mock
set. `mockSet` merges by handler, command name or child declaration, with
later entries winning. A plain array rejects duplicates.

To test five minutes of waiting and three retry delays, save the
[report pipeline](../concepts/durability-and-replay.md#wait-and-retry) as
`report.ts` and this test beside it as `report.test.ts`:

```ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { sha256 } from "@nebula/sdk/steps"
import { assertCalls, mock, mockSequence, mockSet, simulate } from "@nebula/sdk/testing"
import report, { read } from "./report.ts"

test("the digest waits for a successful read", async () => {
  const defaults = mockSet(mock(read, "ready"), mock(sha256, "digest"))
  const busy = Error("not ready")
  const overrides = mockSet(defaults, mockSequence(read, busy, busy, busy, "ready"))
  const result = await simulate(report(), { overrides })

  assert.equal(result.status, "passed")
  assert.equal(result.elapsedMs, 306_000)
  assert.deepEqual(result.calls(read).map(call => call.elapsedMs),
    [300_000, 301_000, 303_000, 306_000])
  assertCalls(result, sha256, [["ready"]])
})
```

```sh
node --test report.test.ts
```

All four attempts share one invocation ID and trace row. `mockSequence`
consumes one fixture per physical call and repeats the final fixture.
For a process exit, throw `Object.assign(Error("busy"), { exitCode: 75 })`
from a mock.

Try `cancelAt: "300.5s"` in the simulation options to cancel during the
first retry delay. Expect a failed result with an `AbortError` and just
one read. Cancellation wins ties with virtual deadlines and signal
deliveries. Active mocks drain first; use your test runner for a real-time
timeout.

## Test a parent and its children

`simulate` runs child pipelines with the same leaf mocks by default.
Use `mockChild` to test the parent in isolation:

```ts
import { child, pipeline } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"
import { assertCalls, assertChildRuns, mock, mockChild, simulate } from "@nebula/sdk/testing"

const digest = pipeline("digest", (text: string) => sha256(text))
const release = pipeline("release", () => child(digest, "v1"))

const tree = await simulate(release(), { overrides: [mock(sha256, "abc")] })
assertChildRuns(tree, digest, [["v1"]])
assertCalls(tree.calls(digest)[0].result!, sha256, [["v1"]])

const parent = await simulate(release(), { overrides: [mockChild(digest, "abc")] })
assertChildRuns(parent, digest, 1)
```

`result.calls(digest)` lists direct children with resolved arguments and
run IDs. Only real children have a nested `.result`. They share the virtual
clock but keep separate traces, attempts and fixture sequences. `mockChild`
matches that declaration alone. Inline calls and other declarations with
the same name still run.

Fixed signatures and schema inputs accept positional callbacks. For
optional, defaulted or rest parameters, use
`mockChild(greet, { withArgs: ([name = "world"], info) => name })`.
This passes an argument tuple and metadata even when the tuple is empty.

## Mock a build

Test the [C build](../../examples/build.ts) with an inert artifact reference
and a typed command callback. Save this as `examples/build.test.ts`:

```ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { exec, snapshot } from "@nebula/sdk/build"
import { artifact, assertCalls, mockBuild, simulate, type Fixture } from "@nebula/sdk/testing"
import build from "./build.ts"

test("both binaries share one snapshot", async () => {
  const compile: Fixture<typeof exec> = (_, { name }) => artifact(name)
  const result = await simulate(build(), {
    overrides: mockBuild({
      snapshot: artifact("source", 10),
      exec: {
        "build-debug": compile, "check-debug": undefined,
        "build-release": compile, "check-release": undefined,
      },
    }),
  })

  assert.equal(result.status, "passed")
  assertCalls(result, snapshot, 1)
  assert.equal(result.output.release.digest, "build-release")
})
```

Run `node --test examples/build.test.ts`. `mockBuild` requires a tree
for commands declaring `outputs`. Use `undefined`
for commands with no output. Unknown commands fail unless you set
`defaultExec`. `mockWorkspace` matches `workspace.exec` and `workspace.snapshot`
separately. See the [nested build test](../../sdk/README.md#test-a-nested-build-directly)
for an example that runs the inner pipeline on its own.

## Simulate a lost response

Run the [registry test](../../examples/recovery.test.ts) with
`node --test examples/recovery.test.ts`. It passes
`interruptions: [{ step: publish, after: "execution" }]` to `simulate`
to discard a response after the mock performs its effect. Add `attempt: 2`
to target the second attempt.

With `recovery: "repeat"`, the mock sees two attempts with one
`idempotencyKey`. The mock registry uses that key to return the same
receipt. A different `runId` creates a separate release.

## Reuse a debugger fixture

Pass a parsed `nebula dev` fixture to `fixtureMocks` from `@nebula/sdk/testing`.
It converts `steps` into overrides. Supply `input` to the pipeline,
`signals` to `simulate` and child responses through `mockChild`.

Steps match by display name first, then handler name. A single reply
repeats; an array is finite and retries consume entries. Use `{ output: null }`
for a void result or `{ error: "busy", exitCode: 75 }` for a process failure.
Replace `{ missing: true }` placeholders before running the relevant steps.
Missing or exhausted replies fail the simulation.
