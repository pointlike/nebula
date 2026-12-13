import { interval, project, source } from "@nebula/sdk/project"
import health from "./operations/health.ts"
import backup from "./operations/backup.ts"
import drill from "./operations/drill.ts"
import { cadence, profile } from "./shared/work.ts"

const chaos = profile.name === "chaos"
const alerts = source({
  secretEnv: "PLAYGROUND_EVENTS",
  events: {
    "replica.lag"(data) {
      if (!data || typeof data !== "object" || !("seconds" in data) ||
          typeof data.seconds !== "number" || !Number.isFinite(data.seconds) || data.seconds < 0) {
        throw new TypeError("Expected nonnegative replica lag in seconds")
      }
      return { seconds: data.seconds }
    },
  },
})

export default project({
  name: "operations",
  pipelines: { health, backup, drill },
  sources: { alerts },
  triggers: {
    health: interval(cadence(chaos ? 25 : 15), health),
    backup: interval(cadence(180), backup),
    // Independent schedules make both faults repeatable and easy to pause.
    busyReplica: interval(cadence(chaos ? 35 : 100), health, { input: { mode: "retry" } }),
    missingOrders: interval(cadence(chaos ? 65 : 220), health, { input: { mode: "failure" } }),
    lagAlert: alerts.on("replica.lag", drill, {
      when: alert => alert.seconds >= 30,
      input: { mode: "retry" },
    }),
  },
})
