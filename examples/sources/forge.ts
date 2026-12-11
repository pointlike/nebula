import { defineWebhookProvider } from "@nebula/sdk/project"

// A reusable adapter sees only metadata selected here and the parsed JSON.
export const forge = defineWebhookProvider({
  name: "Forge",
  authentication: { type: "hmac", header: "X-Forge-Signature" },
  deliveryId: "X-Forge-Delivery",
  eventType: "X-Forge-Event",
  headers: ["X-Forge-Repository"],
  normalize({ event, body, headers }) {
    if (event !== "push") return null
    const repository = headers["x-forge-repository"]
    if (!repository || !body || typeof body !== "object" || !("after" in body) || typeof body.after !== "string") {
      throw new TypeError("Expected a repository and push commit")
    }
    return { type: "push", data: { repository, revision: body.after } }
  },
})
