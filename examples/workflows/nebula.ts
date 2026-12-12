import { project, source } from "@nebula/sdk/project"
import events, { acknowledged, identifier } from "./page.ts"

// The coordinator deduplicates by source + producer event ID, across restarts.
const pager = source({
  secretEnv: "PAGER_KEY",
  events: {
    "incident.opened": data => ({ incident: identifier(data) }),
    "page.answered"(data) {
      if (!data || typeof data !== "object" || !("runId" in data) || typeof data.runId !== "string" ||
          !("key" in data) || typeof data.key !== "string" || !("responder" in data)) {
        throw Error("Expected a page response")
      }
      return { runId: data.runId, key: data.key, data: identifier(data.responder) }
    },
  },
})

export default project({
  name: "workflows",
  pipelines: { events },
  sources: { pager },
  triggers: { page: pager.on("incident.opened", events) },
  signals: { answer: pager.route("page.answered", events, acknowledged) },
})
