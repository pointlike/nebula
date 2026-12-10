import { all, exec, pipeline, source } from "@nebula/sdk"

export default pipeline("build", async () => {
  const tree = source()
  const compile = (mode: "debug" | "release") => exec(`build-${mode}`, {
    input: tree,
    argv: ["make", `MODE=${mode}`],
    outputs: ["bin/hello"],
    cache: { tools: ["cc"] },
  })

  const debug = compile("debug")
  const release = compile("release")
  await all([
    exec("check-debug", { input: debug, argv: ["./bin/hello", "debug"] }),
    exec("check-release", { input: release, argv: ["./bin/hello", "release"] }),
  ])
  return { debug: await debug, release: await release }
})
