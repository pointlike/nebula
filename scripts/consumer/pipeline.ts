import { extension, pipeline, step, type Task } from "@nebula/sdk"
import { snapshot } from "@nebula/sdk/build"
import { run } from "@nebula/sdk/events"
import { interval } from "@nebula/sdk/project"
import { scenario } from "@nebula/sdk/simulation"
import { lineCount, readText } from "@nebula/sdk/steps"
import { counter } from "@nebula/sdk/telemetry"

export const format = step<(id: string, lines: number) => string>("format")
export const report = extension("ci.report", {
  input(value) {
    if (typeof value !== "string") throw TypeError("expected a label")
    return value.trim()
  },
  output(value) {
    if (typeof value !== "number") throw TypeError("expected a report ID")
    return value
  },
})
export const summary = pipeline("summary", async () => {
  const lines: Task<number> = lineCount(readText())
  const label = await format(run.id, lines)
  await counter("summaries").inc()
  return { label, digest: (await snapshot()).digest }
})
export const hourly = interval("1h", summary)
export const peak = scenario({
  duration: "1h30m", workload: { summary: { frequency: 2, priority: "high" } },
  faults: [{ at: "15m", duration: "20s", type: "disconnect", pool: "build" }],
})

function invalidCalls() {
  // @ts-expect-error scenario times are strings, never bare milliseconds
  scenario({ duration: 123 })
  // @ts-expect-error the CLI rejects misspelled options
  scenario({ fleet: { build: { replica: 3 } } })
  // @ts-expect-error only known fault kinds are supported
  scenario({ faults: [{ type: "retry" }] })
  // @ts-expect-error the positional step expects a number or a Task<number>
  format("id", readText())
  // @ts-expect-error the extension accepts a string or a Task<string>
  report(lineCount("text"))
  // @ts-expect-error the built-in returns a number, not a string
  const count: Task<string> = lineCount("text")
}
