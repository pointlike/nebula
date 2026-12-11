import { input, pipeline, step } from "@nebula/sdk"

const log = step<string>("log")

export default pipeline("notify", ({ run, status }) => log(`Build ${run}: ${status}`), {
  inputs: { run: input.string(), status: input.enum(["passed", "failed", "canceled"]) },
})
