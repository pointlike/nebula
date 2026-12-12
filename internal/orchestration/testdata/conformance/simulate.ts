import { mock, simulate } from "@nebula/sdk/testing"
import pipeline, { finished, work } from "./pipeline.ts"

const results: Record<string, unknown> = {}
for (const scenario of process.argv.slice(2)) {
  const result = await simulate(pipeline(scenario), {
    runId: scenario,
    overrides: [mock(work, (label, failures, { attempt }) => {
      if (attempt <= failures) throw Error(`${label}:${attempt}`)
      return `${label}:${attempt}`
    })],
    signals: [{ signal: finished, key: scenario, after: "1s", data: 41 }],
    interruptions: scenario === "recovery" ? [{ step: work, after: "execution", attempt: 2 }] : [],
  })
  results[scenario] = {
    ...result,
    error: result.status === "failed" ? String(result.error) : "",
    calls: result.calls(work),
  }
}
process.stdout.write(JSON.stringify(results))
