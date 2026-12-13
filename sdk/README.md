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
references across the boundary. `settled([a, b])` and
`mapSettled(items, { concurrency: 4 }, fn)` preserve input order and return
`{ status: "passed", value }` or `{ status: "failed", error }`.

`simulate` runs the child with the same leaf mocks by default. To isolate
the parent, use `mockChild(build, "digest")` from `/testing`. Inspect
`result.calls(build)` or check `assertChildRuns(result, build, 1)`.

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
