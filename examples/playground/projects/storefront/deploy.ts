import { input, pipeline } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"
import { log } from "@nebula/sdk/telemetry"
import { produce } from "../shared/work.ts"
import { bundle, verifyCart, type Cart } from "./build.ts"

export const approval = signal("approval", decision => {
  if (decision !== "approve" && decision !== "reject") throw Error("Expected approve or reject")
  return decision
})

export default pipeline("deploy", async ({ version, failCanary }) => {
  const candidate = await bundle("production")
  await log.info("Awaiting checkout approval", {
    runId: run.id, signal: approval.signalName, key: version, digest: candidate.digest,
  })
  const review = await approval({ key: version, timeout: "1h" })
  if (review.status === "timeout") return { version, outcome: "expired" } as const
  if (review.data === "reject") return { version, outcome: "rejected" } as const

  async function route(name: "canary" | "promote" | "rollback", percent: number) {
    const traffic = { version, digest: candidate.digest, candidatePercent: percent, stablePercent: 100 - percent }
    const plan = await produce(name, "production", 5, "traffic.json", JSON.stringify(traffic, null, 2))
    await log.info("Updated checkout traffic", traffic)
    return plan
  }

  await route("canary", 5)
  try {
    const cart: Cart = { sku: "stove", quantity: 2, expectedCents: 5000 }
    await verifyCart("verify-canary", candidate, cart, { worker: "production", duration: 12, fail: failCanary })
  } catch {
    const traffic = await route("rollback", 0)
    return { version, outcome: "rolled-back", traffic } as const
  }
  const traffic = await route("promote", 100)
  return { version, outcome: "deployed", traffic } as const
}, {
  title: "Review and roll out a checkout canary",
  queue: "production",
  concurrency: { group: "storefront-production", policy: "queue" },
  inputs: {
    version: input.string({ default: "v1" }),
    failCanary: input.boolean({ default: false, description: "Inject a one-cent overcharge during verification" }),
  },
})
