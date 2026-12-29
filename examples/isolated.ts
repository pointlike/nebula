import { all, pipeline } from "@nebula/sdk"
import { snapshot, workspace } from "@nebula/sdk/build"
import { builder } from "./environments.ts"

export default pipeline("isolated-build", () => {
  const tree = snapshot(".")
  const build = (mode: "debug" | "release") =>
    workspace(tree, async ws => {
      await ws.exec(`build-${mode}`, ["make", `MODE=${mode}`])
      await ws.exec(`test-${mode}`, ["./bin/hello", mode])
      return ws.snapshot(["bin/hello"])
    }, { environment: builder, resources: { cpu: 1, memory: "512MiB" } })

  return all([build("debug"), build("release")])
})
