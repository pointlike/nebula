import { all, input, pipeline } from "@nebula/sdk"
import { counter, log } from "@nebula/sdk/telemetry"
import { produce, work } from "../shared/work.ts"
import { finishes, mug } from "./product.ts"

export default pipeline("thumbnails", async ({ size }) => {
  await work("prepare-crops", "general", 4, `Square crop: 1280px originals to ${size}px catalog tiles`)
  const tiles = await all(finishes.map(({ sku, color }) =>
    produce(`resize-${sku}`, "build", 9, `${sku}-${size}.svg`, mug(Number(size), [color]))))
  const bytes = tiles.reduce((total, tile) => total + tile.size, 0)
  await counter("media.thumbnails").add(tiles.length)
  await log.info("Rendered product gallery", { size, tiles: tiles.length, bytes })
  return { size, tiles }
}, {
  title: "Render catalog thumbnails",
  queue: "background",
  inputs: { size: input.enum(["160", "320", "640"], { default: "320" }) },
})
