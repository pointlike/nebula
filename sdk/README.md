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

To share a helper via npm, use `@nebula/sdk` as a peer dependency and
provide an explicit `nebula` export pointing to the pure `.js` or `.ts`
module. Give Node and TypeScript matching `default` and `types` exports.
