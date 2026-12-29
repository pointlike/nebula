import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("build", async ({ revision, debug }) => {
  const modes = debug ? ["release", "debug"] : ["release"]
  await log(`Build ${revision} in ${modes.join(" and ")} mode`)
  return { revision, modes }
}, {
  title: "Plan a build",
  inputs: {
    revision: input.string({ default: "main", minLength: 1 }),
    debug: input.boolean({ default: false }),
  },
})
