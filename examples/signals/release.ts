import { input, pipeline, step } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"

export function parseReview(value: unknown) {
  if (value !== "approved" && value !== "rejected") throw new TypeError("Expected a review decision")
  return value
}

export const reviewed = signal("review.completed", parseReview)

// Keep the example runnable offline. Replace the log with a step that
// submits this request to a review service, including the callback address.
const request = step<string>("log")

export default pipeline("release", async ({ version }) => {
  await request(JSON.stringify({ runId: run.id, key: version }))
  const result = await reviewed({ key: version, timeout: "48h" })
  if (result.status === "timeout") return { version, outcome: "expired" }
  return { version, outcome: result.data === "approved" ? "ready" : "held" }
}, {
  title: "Wait for an external review",
  inputs: { version: input.string({ default: "v1.0" }) },
})
