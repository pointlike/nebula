import { pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { pool, seconds, work } from "../shared/work.ts"
import { bundle } from "./build.ts"

export default pipeline("integration", async () => {
  await work("reserve-stock", "general", 10, "Reserve three camp stoves for guest checkout")
  const payment = exec("capture-payment", {
    input: bundle(),
    requires: { pool: pool("test") },
    argv: ["sh", "-ec", `
      sleep "$1"
      charge=$(sh checkout.sh stove 3)
      echo "Captured $charge cents"
      test "$charge" -eq 6750
      echo "$charge" > payment.txt
    `, "capture", seconds(22)],
    outputs: ["payment.txt"],
  })
  const receipt = await exec("refund-order", {
    input: payment,
    requires: { pool: pool("test") },
    argv: ["sh", "-ec", `
      sleep "$1"
      read -r charge < payment.txt
      refund=$((3 * 2250))
      balance=$((charge - refund))
      printf 'Captured: %s\\nRefunded: %s\\nBalance: %s\\n' "$charge" "$refund" "$balance" > receipt.txt
      cat receipt.txt
      test "$balance" -eq 0
    `, "refund", seconds(23)],
    outputs: ["receipt.txt"],
  })
  return { receipt }
}, {
  title: "Reconcile a discounted order and full refund",
  queue: "ci",
  inputs: {},
})
