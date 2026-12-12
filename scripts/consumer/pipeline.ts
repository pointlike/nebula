import { pipeline, step, type Task } from "@nebula/sdk"
import { snapshot } from "@nebula/sdk/build"
import { run } from "@nebula/sdk/events"
import { interval } from "@nebula/sdk/project"
import { lineCount, readText } from "@nebula/sdk/steps"
import { counter } from "@nebula/sdk/telemetry"

export const format = step<(id: string, lines: number) => string>("format")
export const summary = pipeline("summary", async () => {
  const lines: Task<number> = lineCount(readText())
  const label = await format(run.id, lines)
  await counter("summaries").inc()
  return { label, digest: (await snapshot()).digest }
})
export const hourly = interval("1h", summary)

function invalidCalls() {
  // @ts-expect-error the positional step expects a number or a Task<number>
  format("id", readText())
  // @ts-expect-error the built-in returns a number, not a string
  const count: Task<string> = lineCount("text")
}
