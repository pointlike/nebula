import { input, pipeline, sleep } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"
import { log } from "@nebula/sdk/steps"

export function identifier(value: unknown) {
  if (typeof value !== "string" || !/^[a-zA-Z0-9_-]{1,48}$/.test(value)) throw Error("Invalid identifier")
  return value
}

export const acknowledged = signal("page.acknowledged", identifier)

export default pipeline("events", async ({ incident }) => {
  identifier(incident)
  for (const attempt of [1, 2]) {
    if (attempt > 1) await sleep("5s")
    // Send this address to the responder. A late reply cannot ack a new page.
    const key = `${incident}:${attempt}`
    await log(JSON.stringify({ runId: run.id, key }))
    const reply = await acknowledged({ key, timeout: "1m" })
    if (reply.status === "received") {
      return { incident, outcome: "acknowledged", attempt, responder: reply.data } as const
    }
  }
  await log(`Escalate incident ${incident}`)
  return { incident, outcome: "escalated" } as const
}, {
  inputs: { incident: input.string({ default: "outage" }) },
})
