import { interval, project } from "@nebula/sdk/project"
import ingest from "./analytics/ingest.ts"
import transform from "./analytics/transform.ts"
import reports from "./analytics/reports.ts"
import reconcile from "./analytics/reconcile.ts"
import { cadence } from "./shared/work.ts"

export default project({
  name: "analytics",
  pipelines: { ingest, transform, reports, reconcile },
  triggers: {
    ingest: interval(cadence(20), ingest),
    transform: interval(cadence(60), transform),
    reports: interval(cadence(180), reports),
    reconcile: interval(cadence(300), reconcile),
  },
})
