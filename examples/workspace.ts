import { all, pipeline, type Task } from "@nebula/sdk"
import { snapshot, workspace, type Artifact } from "@nebula/sdk/build"

function build(tree: Task<Artifact>, mode: "debug" | "release") {
  return workspace(tree, async ws => {
    await ws.exec(`configure-${mode}`, ["make", "configure", `MODE=${mode}`])
    await ws.exec(`compile-${mode}`, ["make", "compile", `MODE=${mode}`])
    await ws.exec(`link-${mode}`, ["make", "link"])
    await ws.exec(`check-${mode}`, ["./bin/hello", mode])
    return ws.snapshot(["bin/hello"])
  })
}

export default pipeline("build", async () => {
  const tree = snapshot(".")
  const [debug, release] = await all([build(tree, "debug"), build(tree, "release")])
  return { debug, release }
})
