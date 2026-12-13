import { input, pipeline } from "@nebula/sdk"
import { counter } from "@nebula/sdk/telemetry"
import { checkReplica } from "./orders.ts"

const checks = counter("shop.health.checks", { labels: ["mode"] })

export default pipeline("health", async ({ mode }) => {
  await checks.inc({ mode })
  return checkReplica(mode, 0.5)
}, {
  title: "Check the order replica",
  description: "Compare order counts and fail over to the standby if the primary is busy.",
  queue: "background",
  inputs: { mode: input.enum(["healthy", "retry", "failure"], { default: "healthy" }) },
})
