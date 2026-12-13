import { pipeline } from "@nebula/sdk"
import { histogram, log } from "@nebula/sdk/telemetry"
import { produce } from "../shared/work.ts"
import { finishes, preview } from "./product.ts"

export default pipeline("transcode", async () => {
  // One repeatable command holds the encoder slot for the full attempt.
  const clip = await produce("encode-color-loop", "media", 180, "summit-loop.svg", preview())
  await histogram("media.preview_bytes").observe(clip.size)
  await log.info("Encoded storefront preview", { frames: finishes.length, bytes: clip.size })
  return { clip }
}, {
  title: "Transcode the product color loop",
  description: "Holds one media slot for the entire encode. Add a second encoder to drain the queue.",
  queue: "media",
  inputs: {},
})
