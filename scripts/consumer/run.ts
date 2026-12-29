import { all, child, isStepError, pipeline, settled, type StepError } from "@nebula/sdk"
import { defineAdmin, pool, queue, type AdminConfig } from "@nebula/sdk/admin"
import { exec } from "@nebula/sdk/build"
import { fakeConnector } from "@nebula/sdk/connector"
import {
  artifact, assertChildRuns, fixtureMocks, mock, mockBuild, mockChild, mockWorkspace, simulate, simulateTrigger,
  type BindingRequest, type Fixture,
} from "@nebula/sdk/testing"
import { capture, changes, count, format, hourly, npm, peak, publish, registry, report, summary } from "./pipeline.js"

export const ci = queue("ci", { weight: 3 })
export const builders = pool("builders", { description: "CI workers" })
export const admin = defineAdmin({
  queues: [ci], pools: [builders], settings: { defaultQueue: ci },
  projects: { shop: { allowedQueues: [ci, "default"], allowedPools: [builders] } },
} as const satisfies AdminConfig)
const defaultQueue: "ci" = admin.settings.defaultQueue
if (admin.queues[defaultQueue].weight !== 3 || admin.projects.shop.allowedPools[0] !== "builders") {
  throw Error("Admin declaration failed")
}

if (peak.workload?.summary.priority !== "high") throw new Error("Scenario failed")
if (simulateTrigger(hourly).status !== "matched") throw new Error("Trigger failed")
const size: Fixture<typeof count> = files => files.length
const tree: Fixture<typeof capture> = path => artifact("source", path.length)
export const commands = mockBuild({ snapshot: tree, exec: { test: undefined } })
export const workspaceFixtures = mockWorkspace({ exec: { build: ({ argv }) => { void argv[0] } } })
const result = await simulate(summary(), {
  runId: "packed",
  overrides: [
    ...fixtureMocks({ steps: { "ci.changes": { output: ["a", "b"] } } }),
    mock(count, size),
    mock(format, (id, files) => `${id}:${files}`),
    ...commands,
  ],
})
if (result.status === "failed") throw result.error
const path: string = result.calls(capture)[0].input
if (path !== "src" || result.calls(capture)[0].output?.size !== 3) throw new Error("Snapshot failed")
if (result.output.label !== "packed:2" || result.measurements[0].value !== 1) throw new Error("Simulation failed")

const source = changes()
export const checks = settled({ summary: all({ source, files: count(source) }), lint: exec("lint", { argv: ["lint"] }) })
const inspect = pipeline("inspect", async () => {
  const { summary, lint } = await checks
  if (summary.status !== "passed" || summary.value.files !== 1 || summary.value.source[0] !== "ok" ||
      lint.status !== "failed" || !isStepError(lint.error)) throw Error("Named joins failed")
  const failure: StepError = lint.error
  return [failure.kind, failure.exitCode]
})
const checked = await simulate(inspect(), {
  overrides: [mock(changes, ["ok"]), mock(count, size), mock(exec, Object.assign(Error("lint"), { exitCode: 2 }))],
})
if (checked.status === "failed") throw checked.error
if (checked.output[0] !== "process" || checked.output[1] !== 2) throw Error("Missing step error metadata")

const reply: Fixture<typeof report> = label => ({ id: label.length })
const sent = await simulate(report(` ${result.output.label} `), { overrides: [mock(report, reply)] })
if (sent.status === "failed" || sent.output !== 8 || sent.calls(report)[0].output?.id !== 8) {
  throw new Error("Extension failed")
}

const published = await simulate(publish, {
  bindings: [npm, registry],
  overrides: [mock(exec, (command, info) => {
    if ("secretFiles" in command || info.bindings?.[0].name !== "npm-config") throw Error("Missing secret request")
  })],
})
if (published.status === "failed") throw published.error
const requests: readonly BindingRequest[] | undefined = published.calls(exec)[0].bindings
if (requests?.[1].type !== "oci.registry/v1") throw Error("Missing resource request")

const parent = await simulate(child(summary), { overrides: [mockChild(summary, result.output)] })
assertChildRuns(parent, summary, 1)
if (parent.calls(summary)[0].output?.label !== "packed:2") throw new Error("Child fixture failed")

const sink = fakeConnector<{ done: { label: string, digest: string } }>()
const receipt = await sink.emit({ id: "1", type: "done", data: result.output })
if (receipt.status !== "accepted" || sink.events[0].data.digest !== "source") throw new Error("Connector failed")

function invalidCalls() {
  // @ts-expect-error a pool cannot be used as a queue
  defineAdmin({ settings: { defaultQueue: builders } })
  mock(exec, (command, info) => {
    // @ts-expect-error binding metadata is not part of exec input
    command.secretFiles
    // @ts-expect-error file requests are immutable
    info.bindings![0].name = "other"
  })
  // @ts-expect-error simulation accepts only opaque references
  void simulate(publish, { bindings: ["npm-config"] })
  // @ts-expect-error build fixtures require artifacts or void
  mockBuild({ exec: { test: "bad" } })
  // @ts-expect-error the mock must preserve the step result type
  mock(count, "two")
  // @ts-expect-error a mock supplies the raw response, before decoding
  mock(report, 8)
  // @ts-expect-error child fixtures must include the digest
  mockChild(summary, { label: "missing" })
  // @ts-expect-error the event payload must match its type
  sink.emit({ id: "2", type: "done", data: 2 })
}
