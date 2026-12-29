import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("build", async ({ revision }) => {
  await log(`Build requested for ${revision}`)
  return { revision }
}, {
  inputs: { revision: input.string() },
})
