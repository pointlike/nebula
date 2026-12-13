import { interval, onSuccess, project } from "@nebula/sdk/project"
import { cadence } from "./shared/work.ts"
import checks from "./storefront/checks.ts"
import integration from "./storefront/integration.ts"
import build from "./storefront/build.ts"
import staging from "./storefront/staging.ts"
import deploy from "./storefront/deploy.ts"

export default project({
  name: "storefront",
  pipelines: { checks, integration, build, staging, deploy },
  triggers: {
    checks: interval(cadence(30), checks),
    integration: interval(cadence(120), integration),
    build: interval(cadence(180), build),
    staging: onSuccess(build, staging, { input: e => ({ buildRun: e.run.id }) }),
  },
})
