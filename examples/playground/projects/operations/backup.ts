import { pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { gauge, log } from "@nebula/sdk/telemetry"
import { pool, produce, seconds } from "../shared/work.ts"
import { orderCount } from "./orders.ts"

const size = gauge("shop.backup.bytes")
const products = [
  { sku: "mug", cents: 1600 },
  { sku: "tote", cents: 2200 },
  { sku: "notebook", cents: 950 },
]

export default pipeline("backup", async () => {
  const rows = ["order_id,sku,quantity,unit_price_cents"]
  for (let i = 0; i < orderCount; i++) {
    const { sku, cents } = products[i % products.length]
    rows.push(`${10001 + i},${sku},${1 + i % 4},${cents}`)
  }
  const orders = produce("export-orders", "general", 20, "orders.csv", rows.join("\n"))
  const artifact = await exec("seal-backup", {
    requires: { pool: pool("general") },
    input: orders,
    argv: ["sh", "-ec", `
      echo "Checking $1 rows including header"
      test "$(wc -l < orders.csv)" -eq "$1"
      sha256sum orders.csv > SHA256SUMS
      cat SHA256SUMS
      sleep "$2"
    `, "seal", String(rows.length), seconds(15)],
    outputs: ["orders.csv", "SHA256SUMS"],
  })
  await size.set(artifact.size)
  await log.info("Order backup sealed", { orders: orderCount, digest: artifact.digest, bytes: artifact.size })
  return { orders: orderCount, artifact }
}, {
  title: "Back up shop orders",
  description: "Export a batch of orders as CSV with a SHA-256 checksum for restores.",
  queue: "background",
  inputs: {},
})
