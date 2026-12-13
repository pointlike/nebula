import { pipeline } from "@nebula/sdk"
import { counter, log } from "@nebula/sdk/telemetry"
import { produce, work } from "../shared/work.ts"
import { finishes, mug } from "./product.ts"

export default pipeline("uploads", async () => {
  const originals = finishes.map(({ sku, color }) => ({ sku, bytes: mug(1280, [color]).length }))
  const bytes = originals.reduce((total, file) => total + file.bytes, 0)
  await work("scan-originals", "general", 4, `Catalog intake: ${originals.length} SVGs, ${bytes} bytes`)
  const rows = originals.map(({ sku, bytes }) => `${sku},${sku}.svg,1280,1280,${bytes}`)
  const index = await produce("index-uploads", "general", 3, "uploads.csv",
    ["sku,file,width,height,bytes", ...rows].join("\n"))
  await counter("media.uploads").add(originals.length)
  await log.info("Indexed camp mug artwork", { files: originals.length, bytes })
  return { files: originals.length, bytes, index }
}, {
  title: "Index product artwork",
  queue: "background",
  inputs: {},
})
