import { input, map, pipeline } from "@nebula/sdk"
import { counter, log } from "@nebula/sdk/telemetry"
import { produce, work } from "../shared/work.ts"
import { orderBatch, totals } from "./orders.ts"

export default pipeline("transform", async ({ partitions }) => {
  if (!Number.isInteger(partitions)) throw Error("Expected a whole number of partitions")
  const rows = orderBatch()
  await work("plan-partitions", "analytics", 5, `Divide ${rows.length} orders into ${partitions} ranges`)
  const indexes = Array.from({ length: partitions }, (_, i) => i)
  const parts = await map(indexes, { concurrency: 8 }, async i => {
    const start = Math.floor(i * rows.length / partitions)
    const end = Math.floor((i + 1) * rows.length / partitions)
    const { orders, netCents } = totals(rows.slice(start, end))
    const first = rows[start].id, last = rows[end - 1].id
    await work(`rollup-${i + 1}`, "analytics", 2.5, `Orders ${first}–${last}: ${netCents} cents after refunds`)
    return { first, last, orders, netCents }
  })

  const netCents = parts.reduce((sum, part) => sum + part.netCents, 0)
  const csv = parts.map(p => `${p.first},${p.last},${p.orders},${p.netCents}`)
  const rollup = await produce("merge-sales", "analytics", 9, "partitions.csv",
    ["first_order,last_order,orders,net_cents", ...csv].join("\n"))
  await counter("analytics.partitions").add(parts.length)
  await log.info("Merged sales partitions", { partitions, orders: rows.length, netCents })
  return { partitions, orders: rows.length, netCents, rollup }
}, {
  title: "Transform sales by order range",
  description: "Run up to eight partitions at once, then merge the results in order.",
  queue: "analytics",
  inputs: {
    partitions: input.number({ default: 50, min: 1, max: 1000, description: "Number of order ranges" }),
  },
})
