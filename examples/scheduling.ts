import { map, pipeline, step } from "@nebula/sdk"

// The same pipeline runs locally or through a shared coordinator.
const digest = step<(value: string) => string>("sha256", {
  resources: { cpu: 0.25, memory: "8MiB" },
  concurrency: { group: "checksums", limit: 4 },
})

export default pipeline("checksums", async (items: string[] | null) =>
  map(items ?? ["first", "second", "third"], { concurrency: 8 }, item => digest(item)),
  { priority: "normal" },
)
