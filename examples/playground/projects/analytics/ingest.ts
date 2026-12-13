import { all, pipeline } from "@nebula/sdk"
import { counter, log } from "@nebula/sdk/telemetry"
import { produce, work } from "../shared/work.ts"
import { orderBatch, totals } from "./orders.ts"

export default pipeline("ingest", async () => {
  const rows = orderBatch()
  const refunds = rows.filter(row => row.refundCents > 0).length
  await all([
    work("read-checkouts", "analytics", 6, `Read ${rows.length} Northstar orders`),
    work("read-refunds", "analytics", 4, `Matched ${refunds} returns to original orders`),
  ])
  if (new Set(rows.map(row => row.id)).size !== rows.length) throw Error("Duplicate checkout ID")
  const batch = { ...totals(rows), refunds, lastOrder: rows[rows.length - 1].id }
  const checkpoint = await produce("save-checkpoint", "analytics", 3, "checkpoint.json", JSON.stringify(batch, null, 2))
  await counter("analytics.orders_ingested").add(batch.orders)
  await log.info("Checkout batch accepted", batch)
  return { ...batch, checkpoint }
}, {
  title: "Ingest checkouts and returns",
  queue: "analytics",
  inputs: {},
})
