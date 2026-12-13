import { all, input, pipeline } from "@nebula/sdk"
import { counter, log } from "@nebula/sdk/telemetry"
import { produce, work } from "../shared/work.ts"
import { finishes, preview } from "./product.ts"

export default pipeline("publish", async ({ sourceRun }) => {
  await all([
    work("check-listing", "general", 4, `Summit enamel camp mug: ${finishes.length} finishes`),
    work("prepare-gallery", "build", 5, "Embed the color loop for offline viewing"),
  ])
  const page = await produce("publish-listing", "general", 5, "summit.html", `<!doctype html>
<meta charset="utf-8"><title>Summit enamel camp mug | Northstar Supply</title>
<style>body{max-width:32rem;margin:5vh auto;padding:1rem;font:1rem system-ui;color:#223331}
svg{width:100%;height:auto;border-radius:1rem}</style>
${preview()}
<h1>Summit enamel camp mug</h1>
<p>12 fl oz &middot; Pine, Clay or Lake &middot; $24.00</p>`)
  await counter("media.listings_published").inc()
  await log.info("Published Summit listing", { bytes: page.size, finishes: finishes.length })
  return { sourceRun, page }
}, {
  title: "Publish the storefront preview",
  queue: "background",
  inputs: { sourceRun: input.string({ default: "manual", description: "Originating transcode run" }) },
})
