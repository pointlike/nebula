import { step } from "@nebula/sdk"
import { exec, type ExecInput } from "@nebula/sdk/build"
import { gauge, log } from "@nebula/sdk/telemetry"
import { pool, profile, seconds } from "../shared/work.ts"

export const orderCount = 24 + Math.abs(profile.seed % 16)
const requires = { pool: pool("general") }
const missing = gauge("shop.replica.missing_orders", { labels: ["replica"] })

export async function checkReplica(mode: "healthy" | "retry" | "failure", backoffSeconds: number) {
  let replica = "primary"
  if (mode === "retry") {
    // All attempts receive the same command. Exhaust the primary's native
    // retry policy, then make a separate read against the healthy standby.
    const delay = Math.round(Number(seconds(backoffSeconds)) * 1000)
    const readPrimary = step<ExecInput>("exec", {
      requires,
      retry: { attempts: 3, delay, backoff: "exponential" },
    })
    await log.warn("Primary is busy; retrying with exponential backoff", { initialDelayMs: delay })
    try {
      await readPrimary({ argv: ["sh", "-ec", "echo 'Order index is rebuilding' >&2; exit 75"] })
    } catch (error) {
      if (!(error instanceof Error) || !error.message.endsWith("exit status 75")) throw error
      await log.warn("Primary still busy after three attempts; reading the standby")
      replica = "standby"
    }
  }

  const visible = mode === "failure" ? orderCount - 2 : orderCount
  await missing.set(orderCount - visible, { replica })
  const fields = { replica, expected: orderCount, visible }
  if (visible !== orderCount) await log.error("Replica is missing orders", fields)
  await exec(`check-${replica}`, {
    requires,
    argv: ["sh", "-ec", 'sleep "$1"; echo "$2 of $3 orders visible"; test "$2" -eq "$3"',
      replica, seconds(2), String(visible), String(orderCount)],
  })
  await log.info("Order counts match", fields)
  return { replica, orders: visible }
}
