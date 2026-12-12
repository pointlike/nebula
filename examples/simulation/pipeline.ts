import { pipeline, sleep, step } from "@nebula/sdk"

const cache = step<string, boolean>("cache", {
  retry: { attempts: 2, delay: "250ms" },
})
const rebuild = step<string>("rebuild", {
  requires: { pool: "linux" },
  resources: { cpu: 1, memory: "512MiB" },
  recovery: "repeat",
})
const publish = step<string>("publish", {
  concurrency: { group: tag => `publish:${tag}`, limit: 1 },
})

export default pipeline("release", async ({ tag }: { tag: string }) => {
  let hit = false
  try {
    hit = await cache(tag)
  } catch {
    // Only the final failure reaches the pipeline, after both attempts.
    await sleep("1s")
  }
  if (!hit) await rebuild(tag)
  await publish(tag)
})
