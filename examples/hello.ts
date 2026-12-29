import { all, input, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"

export default pipeline("build", async ({ source }) => {
  const tree = snapshot(source)

  function check(mode: "debug" | "release") {
    const binary = exec(`build-${mode}`, {
      input: tree,
      argv: ["make", `MODE=${mode}`],
      outputs: ["bin/hello"],
    })
    return exec(`check-${mode}`, { input: binary, argv: ["./bin/hello", mode] })
  }

  await all([check("debug"), check("release")])
  return "Both builds passed"
}, {
  inputs: { source: input.string({ default: "hello" }) },
})
