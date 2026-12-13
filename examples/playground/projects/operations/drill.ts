import { input, pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { counter, log } from "@nebula/sdk/telemetry"
import { pool, seconds } from "../shared/work.ts"
import backup from "./backup.ts"
import { checkReplica } from "./orders.ts"

const drills = counter("shop.restore.drills", { labels: ["mode"] })
const requires = { pool: pool("general") }

export default pipeline("drill", async ({ mode }) => {
  await drills.inc({ mode })
  const { orders, artifact } = await backup()
  await exec("restore-order-index", {
    requires,
    input: artifact,
    argv: ["sh", "-ec", `
      sha256sum -c SHA256SUMS
      tail -n +2 orders.csv | cut -d, -f1 | sort -u > order.ids
      test "$(wc -l < order.ids)" -eq "$1"
      echo "Restored $1 distinct order IDs"
      sleep "$2"
    `, "restore", String(orders), seconds(30)],
  })
  await log.info("Restored order index; checking replication", { orders, mode })
  if (mode === "timeout") {
    // This deadline belongs to the command, not the whole Nebula run.
    const deadline = seconds(20)
    await log.warn("Replica will miss the command deadline", { deadlineSeconds: Number(deadline) })
    await exec("await-replica", {
      requires,
      argv: ["timeout", "--foreground", deadline, "sleep", seconds(40)],
    })
    throw new Error("Expected the replica command to time out")
  }
  const result = await checkReplica(mode, 4)
  return { mode, ...result }
}, {
  title: "Rehearse an order restore",
  description: "Verify a fresh backup, rebuild the index and exercise replica recovery.",
  queue: "background",
  inputs: {
    mode: input.enum(["healthy", "retry", "failure", "timeout"], {
      default: "healthy",
      description: "Clean restore, busy primary with failover, missing orders or command timeout.",
    }),
  },
})
