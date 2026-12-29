import { all, pipeline } from "@nebula/sdk"
import { snapshot } from "@nebula/sdk/build"
import { buildAndCheck } from "./compile.ts"

export default pipeline("build", async () => {
  const tree = snapshot(".")
  const [debug, release] = await all([
    buildAndCheck(tree, "debug"),
    buildAndCheck(tree, "release"),
  ])
  return { debug, release }
})
