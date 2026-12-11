import { input, pipeline, step } from "@nebula/sdk"

const digest = step<string, string>("sha256")
const log = step<string>("log")

export default pipeline("release", async params => {
  const { revision, arch, debug, rollout } = params
  const build = { revision, arch, mode: debug ? "debug" : "release" }
  const id = await digest(JSON.stringify(build))
  const tag = `${arch}-${id.slice(0, 12)}`
  await log(`Plan ${tag} from ${revision} for ${rollout}% of ${arch} users`)
  return { tag, build, rollout }
}, {
  title: "Plan a release",
  description: "Generate a reproducible build tag and preview a staged rollout.",
  inputs: {
    revision: input.string({ default: "main", description: "Branch, tag or commit" }),
    arch: input.enum(["x86_64", "arm64"], { default: "x86_64" }),
    debug: input.boolean({ default: false }),
    rollout: input.number({ default: 10, min: 0, max: 100, description: "Percentage of users" }),
  },
})
