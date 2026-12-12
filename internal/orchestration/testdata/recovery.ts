import { all, pipeline, sleep, step, type Task } from "@nebula/sdk"
import { signal } from "@nebula/sdk/events"

const work = step<(index: number, inputs: string[]) => string>("work", {
  retry: { attempts: 3, delay: "1s" },
})
const approval = signal("approval", String)

export default pipeline("recovery", async (graph: number[][]) => {
  const nodes: Task<string>[] = []
  for (const parents of graph) {
    const inputs = parents.map(i => nodes[i])
    nodes.push(work(nodes.length, inputs.length ? all(inputs) : []))
  }
  const [results, receipt] = await all([
    all(nodes), approval({ key: "release", timeout: "1m" }), sleep("5s"),
  ])
  if (receipt.status !== "received") throw Error("missing approval")
  return work(nodes.length, [...results, receipt.data])
})
