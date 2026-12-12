import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("notify", ({ run, status }) => log(`Build ${run}: ${status}`), {
  inputs: { run: input.string(), status: input.enum(["passed", "failed", "canceled"]) },
})
