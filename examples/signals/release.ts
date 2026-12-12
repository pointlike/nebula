import { input, pipeline } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"
import { log } from "@nebula/sdk/steps"

export function parseReview(value: unknown) {
  if (value !== "approved" && value !== "rejected") throw new TypeError("Expected a review decision")
  return value
}

export const reviewed = signal("review.completed", parseReview)

export default pipeline("release", async ({ version }) => {
  // Replace the log with a step that sends this request to a review service.
  await log(JSON.stringify({ runId: run.id, key: version }))
  const result = await reviewed({ key: version, timeout: "48h" })
  if (result.status === "timeout") return { version, outcome: "expired" }
  return { version, outcome: result.data === "approved" ? "ready" : "held" }
}, {
  title: "Wait for an external review",
  inputs: { version: input.string({ default: "v1.0" }) },
})
