import { project, source } from "@nebula/sdk/project"
import release, { parseReview, reviewed } from "./release.ts"

const reviews = source({
  secretEnv: "REVIEW_KEY",
  events: {
    "review.finished"(event) {
      if (!event || typeof event !== "object" ||
          !("runId" in event) || typeof event.runId !== "string" ||
          !("version" in event) || typeof event.version !== "string" ||
          !("decision" in event)) throw new TypeError("Expected a review event")
      return { runId: event.runId, key: event.version, data: parseReview(event.decision) }
    },
  },
})

export default project({
  name: "signals",
  pipelines: { release },
  sources: { reviews },
  signals: { result: reviews.route("review.finished", release, reviewed) },
})
