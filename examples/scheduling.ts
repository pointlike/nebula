import { map, pipeline, step } from "@nebula/sdk"

// The same pipeline runs locally or through a shared coordinator.
const report = step<string>("log", {
  resources: { cpu: 0.25, memory: "8MiB" },
  concurrency: { group: "reports", limit: 4 },
})

export default pipeline("reports", async (items: string[] | null) =>
  map(items ?? ["first", "second", "third"], { concurrency: 8 }, async item => {
    await report(`Processed ${item}`)
    return item
  }),
  { priority: "normal" },
)
