# TypeScript SDK reference

[Documentation](../README.md) · [Pipelines and tasks](../concepts/pipelines-and-tasks.md) · [Testing](../guides/testing.md)

The CLI embeds the orchestration runtime. For types and Node tests, use
the `@nebula/sdk` tarball from the same v0.1.0 build. See
[Installation](../getting-started/installation.md) for setup.

## Choose an import

| Module | Use it for |
| --- | --- |
| `@nebula/sdk` | `pipeline`, `step`, `extension`, `input`, `child`, joins, `sleep`, scheduling and recovery |
| `@nebula/sdk/steps` | `log` for run messages |
| `@nebula/sdk/build` | [Artifacts and commands](../guides/builds.md): `snapshot`, `exec`, `workspace`, `Artifact` |
| `@nebula/sdk/events` | [Durable signals](../guides/signals-and-events.md): `signal`, `run.id` |
| `@nebula/sdk/telemetry` | [Observability](../operations/observability.md): `progress`, `counter`, `gauge`, `histogram`, structured `log` |
| `@nebula/sdk/project` | [Project configuration](../guides/projects.md) and [automation](../guides/automation.md) in `nebula.ts` |
| `@nebula/sdk/admin` | `defineAdmin`, `queue`, `pool` in a separate [administrative entry](../operations/administration.md) |
| `@nebula/sdk/simulation` | `scenario` in a [fleet study](../guides/simulation.md) |
| `@nebula/sdk/testing` | Node: `simulate`, mocks, fixtures, assertions and trigger previews |
| `@nebula/sdk/connector` | Node: `connect`, `fakeConnector` for external event producers |

The first five modules are available to pipelines. Keep Node-only helpers
out of the pipeline's imports. The CLI runs orchestration in a restricted
VM: use steps for I/O and `sleep` for delays. `Date`, `Math.random`,
`fetch`, `setTimeout`, Node built-ins, `require()` and dynamic imports
are unavailable.

## Declare a pipeline

`pipeline(name, body, options?)` returns a callable declaration. Make the
entry pipeline the default export. Use `inputs` for validation, inferred parameters
and a generated launch form. Save this as `labels.ts`:

```ts
import { all, input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("labels", async ({ targets }) => {
  const labels = targets.map(target => `build-${target.name}`)
  await all(labels.map(label => log(label)))
  return labels
}, {
  jobs: 2, timeout: "1m", queueTimeout: "10s",
  inputs: {
    targets: input.array(input.object({
      name: input.string({ pattern: "^[a-z]+$", example: "linux" }),
    }), { minItems: 1 }),
    notes: input.string({ multiline: true, optional: true }),
  },
})
```

```sh
nebula describe labels.ts
nebula run --input '{"targets":[{"name":"linux"}]}' labels.ts
```

Schema fields are required unless defaulted or `optional: true`. Unknown
keys, explicit `null` and wrong types fail validation. Defaults apply
recursively before the group selector and body. Use `default: {}` on an
object to apply its field defaults when the whole object is omitted.
`label`, `description`, `placeholder` and `example` guide the form.

| Constructor | Constraints |
| --- | --- |
| `input.string(options?)` | `minLength`, `maxLength` in Unicode code points; `pattern` uses a portable regex subset; `multiline` controls the editor |
| `input.number(options?)`, `input.integer(options?)` | Finite numbers or safe integers; inclusive `min`, `max` |
| `input.boolean(options?)`, `input.enum(values, options?)` | Boolean or one of the listed strings |
| `input.array(item, options?)`, `input.object(fields, options?)` | Array bounds `minItems`, `maxItems`; nested schemas for objects |

`InputSchema`, `SuppliedInputs<S>` and `InputParams<S>` describe the
schema, caller input and normalized body parameter respectively.
Without a schema, the CLI supplies the single JSON `--input` value or
`null`. For calls inside TypeScript, annotate the parameters to infer a
positional signature, or specify the types explicitly:

```ts
import { pipeline } from "@nebula/sdk"

const size = pipeline<string[], number>("size", xs => xs.length)
const repeat = pipeline<(name: string, count: number) => string>(
  "repeat", (name, count) => name.repeat(count),
)

export default pipeline("example", () => repeat("a", size(["x", "y"])))
```

`pipeline<I, O>` takes **one input**, even when `I` is an array or tuple.
Use `pipeline<void, O>` for zero arguments. A body can return a value,
promise or task. `child(declaration, ...args)` runs a module-level
declaration in a separate run and maps an `undefined` result to `null`.

## Call a handler

Use `await log(message)` from `@nebula/sdk/steps` to write one message
to the run log. Keep ordinary calculations in TypeScript.

`snapshot(path: string)` from `@nebula/sdk/build` returns a `Task<Artifact>`.
Pass a directory relative to the runner's `--allow-read` root, or `.` for
the whole root. The `snapshot` step takes the path as a JSON string.
See [Builds](../guides/builds.md#choose-a-source-directory) for examples.

`step(name, options?)` references a registered handler. For example, declare
the signature of a two-argument handler installed by an operator:

```ts
import { step } from "@nebula/sdk"
import type { Artifact } from "@nebula/sdk/build"

type Mode = "debug" | "release"
const compile = step<(tree: Artifact, mode: Mode) => Artifact>("ci.compile")
```

- `step(name)` takes no arguments and returns a `Task<void>` when called.
  `step<I>(name)` takes one input and returns `Task<void>`.
  `step<I, O>(name)` takes one input and returns `Task<O>`; `void` as
  input means zero arguments.
- `step<F>(name)` accepts a fixed-arity function signature. Use an array
  for a variable-length list and an options object for optional fields.
  The handler receives JSON `null` for zero arguments, the value for one
  and an array for several.
- `extension(name, { input, output, ...options })` validates one resolved
  argument before scheduling and decodes the successful response. Both
  decoders must be synchronous and deterministic. An input error prevents
  dispatch. An output error rejects the task after the successful call
  was recorded, without retrying it.
- With inferred decoders the raw response type is `unknown`.
  `extension<I, O>` sets the raw response type to `O`.
  `extension<I, O, Wire>` gives mocks and call records a distinct wire type.
  See [Extensions](../guides/extensions.md) for handler installation and grants.

### Tasks and failures

Direct arguments accept values or tasks. `Task<T>` is a lazy `PromiseLike<T>`;
reuse a handle to share one invocation. Resolve nested tasks before
serialization. `all` and `settled` join arrays or objects of tasks.
`map` and `mapSettled` take `(items, { concurrency }, (item, index) => …)`
and return promises of arrays in input order.

`Settled<T>` is `{ status: "passed", value: T }` or
`{ status: "failed", error: unknown }`. `isStepError(error)` narrows to
`StepError` with `step`, `attempt`, optional `exitCode` and `kind`:
`handler`, `process`, `timeout`, `queue-timeout`, `canceled`,
`invalid-input`, `invalid-result`, `indeterminate` or `unknown`.

## Control scheduling and recovery

Use `PipelineOptions` for a run and `StepOptions` for an individual handler.
The coordinator also enforces [worker capacity and scheduling limits](../operations/distributed-execution.md).

| Option | Scope and meaning |
| --- | --- |
| `jobs` | Pipeline: 1–1,000,000 simultaneous step attempts. Timers, signals and retry delays use no slot. |
| `timeout` | Pipeline: one execution turn including queue time. Step: time from authorization, per attempt. |
| `queueTimeout` | Pipeline: run group wait and default step queue limit. Step: override from ready to authorization, per attempt. |
| `queue`, `priority` | Pipeline: queue name and `critical`, `high`, `normal`, `low` or `idle` priority. |
| `concurrency` | Pipeline: `{ group, policy }` with `queue`, `reject`, `latest` or `cancel-previous`. Step: `{ group, limit }`. A group is a string or selector over resolved arguments. |
| `resources`, `requires` | Step: `cpu` in cores or `{ min, preferred }`, `memory` and `disk` in bytes or binary units such as `"1GiB"`; placement by `os`, `arch`, `labels`, `pool`. |
| `preemption` | Step: `"never"` or `"restart"`. Choose restart only for repeatable work. |
| `retry`, `recovery` | `step`, `extension`, `exec`: [retry known failures or recover an interrupted step](../concepts/durability-and-replay.md). Defaults: one attempt and `"stop"`. |

`sleep(duration)` returns a durable `Task<void>`. Durations use whole
milliseconds or `ms`, `s`, `m`, `h`, `d` strings, up to 36,500 days.
Timeouts must be positive. Pipeline queue names use
1–100 ASCII letters, digits, `.`, `_` or `-`, starting with a letter
or digit. Explicit CLI limits override pipeline defaults. Inline calls
share the owning run's limits; children can narrow job and time limits.

Use `environment(name, { image, network? })` on `exec` or a whole
workspace. Network defaults to `"none"`; `"bridge"` needs permission.
Use `secretFiles` and `resourceFiles` on `exec`, `extension` or namespaced
`step` declarations to request files by logical name. Environment variables
hold paths. `secret(name)` and `resource(name, type)` references cannot
be serialized. Mutable workspaces exclude file bindings, retries and recovery.

## Distribute a pipeline helper

For local helpers, use static relative imports or re-exports with explicit
`.ts` or `.js` extensions. The module root defaults to the entry directory.
Use `--module-root .` to share helpers under the current directory.
Relative imports must stay under the root and avoid symlinks and
`node_modules`.

For reuse across projects, give an npm package an explicit `nebula` export
pointing to pure `.ts` or `.js`. In a **separate package directory**, save
these files as `index.ts` and `package.json`:

```ts
import { pipeline } from "@nebula/sdk"

export const buildLabel = pipeline("build-label", (revision: string) =>
  `build-${revision.slice(0, 12)}`)
```

```json
{
  "name": "@acme/build-label",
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

Use the SDK as a peer so Node simulations and the application share one
task resolver. With TypeScript and the matching SDK installed locally for
development, run in that package directory:

```sh
npx tsc --strict --module NodeNext --target ES2021 --declaration --outDir dist index.ts
npm pack
```

In the consuming project, install the matching SDK and
`npm install /path/to/acme-build-label-1.0.0.tgz`. Import the helper normally:

```ts
import { pipeline } from "@nebula/sdk"
import { buildLabel } from "@acme/build-label"

export default pipeline("release", () => buildLabel("v1.2.3"))
```

Use exact subpaths such as `"./events"`. Keep Node I/O in a separate entry
without a `nebula` condition. Inside a package, use relative imports confined
to it or another opted-in package installed at the same top level.
Symlinked installs, nested version resolution and wildcard exports are
unsupported.

Install dependencies in the module root's `node_modules` before running
or publishing. Commit the lockfile and use `npm ci` for repeatable installs.
Nebula bundles the reachable sources at compile time. A published revision
carries them to the coordinator and workers without registry access.
