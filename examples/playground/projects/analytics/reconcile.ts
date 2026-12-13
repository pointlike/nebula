import { all, pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { gauge, log } from "@nebula/sdk/telemetry"
import { pool, produce, seconds, work } from "../shared/work.ts"
import { orderBatch, totals } from "./orders.ts"

export default pipeline("reconcile", async () => {
  const rows = orderBatch()
  // The processor's settlement window closes five orders before checkout's.
  const payouts = rows.slice(0, -5)
  await all([
    work("read-sales-ledger", "analytics", 20, `Read ${rows.length} checkout entries`),
    work("read-payouts", "analytics", 25, `Load settlements through order ${payouts[payouts.length - 1].id}`),
  ])
  const deposits = new Map(payouts.map(row => [row.id, row.grossCents - row.refundCents]))
  const pending = rows.filter(row => !deposits.has(row.id) && row.grossCents > row.refundCents)
  const pendingCents = totals(pending).netCents
  const paidCents = [...deposits.values()].reduce((sum, amount) => sum + amount, 0)
  const lines = pending.map(row => `${row.id},${row.sku},${row.grossCents - row.refundCents}`)
  const statement = await produce("export-pending", "analytics", 15, "pending-payouts.csv",
    ["order,sku,outstanding_cents", ...lines].join("\n"))

  // Verify the actual exported statement against the checkout ledger.
  await exec("balance-payouts", {
    input: statement,
    requires: { pool: pool("analytics") },
    recovery: "repeat",
    argv: ["sh", "-ec", `
      sleep "$1"
      pending=0
      {
        read -r header
        while IFS=, read -r order sku cents; do
          pending=$((pending + cents))
        done
      } < pending-payouts.csv
      echo "$2 cents settled, $pending cents pending, $3 cents expected"
      test "$(($2 + pending))" -eq "$3"
    `, "balance", seconds(30), String(paidCents), String(totals(rows).netCents)],
  })
  await gauge("analytics.pending_payout_usd").set(pendingCents / 100)
  await log.info("Balanced processor deposits", { paidCents, pendingCents, pending: pending.length })
  return { paidCents, pendingCents, statement }
}, {
  title: "Reconcile processor payouts",
  queue: "analytics",
  inputs: {},
})
