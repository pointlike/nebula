import { all, pipeline, sleep, step } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"

// Each physical attempt fails until its number exceeds the second argument.
type Work = (label: string, failures: number) => string
export const work = step<Work>("work")
const publish = step<Work>("work", {
  retry: { attempts: 3, delay: "1s", backoff: "exponential", maxDelay: "1.5s" },
  recovery: "repeat",
})
export const finished = signal("tests.finished", raw => {
  if (typeof raw !== "number") throw Error("expected count")
  return { count: raw + 1 }
})

const source = work("source", 0)
const branch = pipeline("branch", async (name: string) => {
  const ref = await source
  return work(`${name}:${ref}`, 0)
})
const checks = pipeline("checks", async (failures: number) => {
  const results = await all([work(source, failures), work("unit", 0), work("lint", failures)])
  return results.join(",")
})
const midway = pipeline("midway", async () => {
  await sleep("1.001s")
  return work("awake", 0)
})

export default pipeline("conformance", async (scenario: string) => {
  switch (scenario) {
    case "native": {
      work("unused", 0)
      const results = await Promise.all([branch("a"), branch("b")])
      return [...results, await source]
    }
    case "grouped":
    case "failures":
      return work(checks(scenario === "failures" ? 1 : 0), 0)
    case "retry": {
      sleep("30d")
      const shared = publish("v1", 2)
      return all([shared, midway(), shared])
    }
    case "exhausted":
      try { return await publish("v2", 3) }
      catch (error) { return work(String(error), 0) }
    case "recovery":
      return publish("v3", 3)
    case "signals": {
      const receipt = finished({ key: run.id, timeout: "1h" })
      const [a, b] = await all([receipt, receipt])
      const expired = await finished({ key: "missing", timeout: "2m" })
      return { a, shared: a === b, expired }
    }
    default:
      throw Error(`Unknown scenario: ${scenario}`)
  }
})
