import { all, child, mapSettled, pipeline, settled, sleep, step } from "@nebula/sdk"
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
const identify = pipeline("identify", (value: string, index: number) => {
  if (index < 0) throw Error("negative index")
  return { id: run.id, value, index }
})
const delayed = pipeline("delayed", async () => { await sleep("3s"); return "done" })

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
    case "jitter-🌍": {
      const read = step<Work>("work", {
        retry: {
          attempts: 4, delay: "1s", backoff: "exponential", maxDelay: "1.5s", jitter: true,
          when: { kinds: ["handler", "process"], exitCodes: [75] },
        },
      })
      return all([read("a", 3), read("b", 2)])
    }
    case "exhausted":
      try { return await publish("v2", 3) }
      catch (error) { return work(String(error), 0) }
    case "recovery":
      return publish("v3", 3)
    case "timers":
      await Promise.race([sleep("1s"), sleep("1h")])
      return "early"
    case "race":
      await Promise.race([sleep("1s"), child(delayed)])
      return "early"
    case "backoff":
      return Promise.race([sleep("10ms").then(() => "early"), publish("busy", 1)])
    case "children": {
      const task = child(identify, source, 2)
      const [a, b] = await all([task, task])
      const [failed] = await settled([child(identify, "bad", -1)])
      return { a, shared: a === b, rejected: failed.status === "failed" && String(failed.error) }
    }
    case "settled": {
      const items = await mapSettled([1, 0, 0], { concurrency: 1 }, failures => work("item", failures))
      return items.map(r => r.status === "passed" ? r.value : String(r.error))
    }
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
