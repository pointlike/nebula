import { all, pipeline } from "@nebula/sdk"
import { gauge, log } from "@nebula/sdk/telemetry"
import { produce, work } from "../shared/work.ts"
import { catalog, orderBatch, totals } from "./orders.ts"

function usd(cents: number) {
  return (cents / 100).toFixed(2)
}

export default pipeline("reports", async () => {
  const rows = orderBatch()
  await all([
    work("load-ledger", "analytics", 20, `Read ${rows.length} orders including refunds`),
    work("load-products", "analytics", 12, `Resolve ${catalog.length} outdoor product lines`),
  ])
  const sales = catalog.map(({ sku, name }) => ({
    sku, name, ...totals(rows.filter(row => row.sku === sku)),
  })).sort((a, b) => b.netCents - a.netCents)
  const summary = totals(rows)
  const lines = sales.map(s => [s.sku, s.name, s.orders, usd(s.grossCents), usd(s.refundCents), usd(s.netCents)].join(","))
  const table = sales.map(s => `<tr><th>${s.name}</th><td>${s.orders}</td>
    <td>$${usd(s.refundCents)}</td><td>$${usd(s.netCents)}</td>
    <td><meter value="${s.netCents}" max="${summary.netCents}"></meter></td></tr>`)
  const [csv, html] = await all([
    produce("export-sales", "analytics", 15, "sales.csv",
      ["sku,product,orders,gross_usd,refunds_usd,net_usd", ...lines].join("\n")),
    produce("render-sales", "analytics", 25, "sales.html", `<!doctype html>
<meta charset="utf-8"><title>Northstar Supply | Sales</title>
<style>body{max-width:50rem;margin:5vh auto;padding:1rem;font:1rem system-ui;color:#173b39}
table{width:100%;border-collapse:collapse;font-variant-numeric:tabular-nums}
th,td{padding:.75rem;text-align:right;border-bottom:1px solid #dfe8e5}th:first-child{text-align:left}</style>
<h1>Northstar Supply &middot; Sales</h1>
<p>${summary.orders} orders &middot; $${usd(summary.netCents)} net sales after $${usd(summary.refundCents)} in refunds</p>
<table><thead><tr><th>Product</th><th>Orders</th><th>Refunds</th><th>Net sales</th><th>Share</th></tr></thead>
<tbody>${table.join("\n")}</tbody></table>`),
  ])
  await gauge("analytics.net_sales_usd").set(summary.netCents / 100)
  await log.info("Published sales reports", { ...summary, topProduct: sales[0].sku })
  return { ...summary, csv, html }
}, {
  title: "Export product sales as CSV and HTML",
  queue: "analytics",
  inputs: {},
})
