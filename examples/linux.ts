import { input, pipeline } from "@nebula/sdk"
import { exec, snapshot, workspace } from "@nebula/sdk/build"
import { jobLimits, recipe, verify } from "./linux/recipe.ts"

const requires = { os: "linux", arch: "amd64" }

export default pipeline("linux", async ({ jobs }) => {
  const stages = recipe(jobs)
  // Only the pinned archive crosses the input boundary. Keep the unpacked
  // tree (including kernel symlinks) and both Kbuild runs on one worker.
  const images = await workspace(snapshot("."), async ws => {
    for (const [name, argv] of stages) await ws.exec(name, argv)
    return ws.snapshot(["images"])
  }, { requires, resources: { cpu: jobs, memory: "2GiB", disk: "3GiB" } })

  // Check a fresh materialization, without access to any build intermediates.
  await exec("verify-images", { input: images, argv: verify, requires })
  return images
}, {
  inputs: { jobs: input.number({ ...jobLimits, description: "Parallel Make jobs per kernel" }) },
})
