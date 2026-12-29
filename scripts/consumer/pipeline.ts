import { extension, input, pipeline, resource, secret, step, type Resource, type Secret, type Task } from "@nebula/sdk"
import { exec, snapshot, workspace } from "@nebula/sdk/build"
import { run } from "@nebula/sdk/events"
import { interval } from "@nebula/sdk/project"
import { scenario } from "@nebula/sdk/simulation"
import { log } from "@nebula/sdk/steps"
import { counter } from "@nebula/sdk/telemetry"

export const compile = exec
export const capture = snapshot
export const sandbox = workspace

export const npm: Secret = secret("npm-config")
export const registry = resource("releases", "oci.registry/v1")
export const publish: Task<void> = exec("publish", {
  argv: ["npm", "publish"], secretFiles: { NPM_CONFIG_USERCONFIG: npm }, resourceFiles: { REGISTRY: registry },
})
export const changes = step<() => string[]>("ci.changes")
export const count = step<string[], number>("ci.count")
export const format = step<(id: string, files: number) => string>("ci.format", { secretFiles: { CONFIG: npm } })
export const report = extension<string, number, { id: number }>("ci.report", {
  resourceFiles: { REGISTRY: registry },
  input(value) {
    if (typeof value !== "string") throw TypeError("expected a label")
    return value.trim()
  },
  output(value) {
    if (!value || typeof value !== "object" || !("id" in value) || typeof value.id !== "number") {
      throw TypeError("expected a report ID")
    }
    return value.id
  },
})
export const summary = pipeline("summary", async () => {
  const files: Task<number> = count(changes())
  const label = await format(run.id, files)
  await counter("summaries").inc()
  return { label, digest: (await capture("src")).digest }
})
export const hourly = interval("1h", summary)
// Emitting the consumer declaration must use only public SDK type names.
export const release = pipeline("release", args => args, {
  inputs: { targets: input.array(input.object({
    region: input.enum(["eu", "us"]), copies: input.integer({ default: 1 }),
  })) },
})
export const nightly = interval("24h", release, { input: { targets: [{ region: "eu" }] } })
export const peak = scenario({
  duration: "1h30m", workload: { summary: { frequency: 2, priority: "high" } },
  faults: [{ at: "15m", duration: "20s", type: "disconnect", pool: "build" }],
})

function invalidCalls() {
  // @ts-expect-error a reference is not a plain name or a credential
  const raw: Secret = { name: "npm-config" }
  // @ts-expect-error resource retains its exact version
  const incompatible: Resource<"oci.registry/v2"> = registry
  // @ts-expect-error resource requires a type
  resource("releases")
  // @ts-expect-error a secret cannot be supplied as plain environment data
  exec("x", { argv: ["x"], env: { CONFIG: npm } })
  // @ts-expect-error file bindings must use the right kind of reference
  exec("x", { argv: ["x"], secretFiles: { CONFIG: registry } })
  // @ts-expect-error secrets cannot supply resources
  step("ci.tag", { resourceFiles: { REGISTRY: npm } })
  // @ts-expect-error snapshot requires a directory path
  capture()
  // @ts-expect-error snapshot takes a string, not an options object
  snapshot({ path: "src" })
  // @ts-expect-error workspaces do not support file bindings
  workspace(snapshot("."), () => {}, { secretFiles: { CONFIG: npm } })
  // @ts-expect-error scenario times are strings, never bare milliseconds
  scenario({ duration: 123 })
  // @ts-expect-error the CLI rejects misspelled options
  scenario({ fleet: { build: { replica: 3 } } })
  // @ts-expect-error only known fault kinds are supported
  scenario({ faults: [{ type: "retry" }] })
  // @ts-expect-error the positional step expects a number or a Task<number>
  format("id", changes())
  // @ts-expect-error the extension accepts a string or a Task<string>
  report(count(["text"]))
  // @ts-expect-error the log returns a void task
  const message: Task<string> = log("text")
}
