import { project } from "@nebula/sdk/project"
import budget from "./budget.ts"

export default project({ name: "telemetry", pipelines: { budget } })
