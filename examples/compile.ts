import { pipeline } from "@nebula/sdk"
import { exec, type Artifact } from "@nebula/sdk/build"

type Mode = "debug" | "release"

export const buildAndCheck = pipeline("build-and-check", async (tree: Artifact, mode: Mode) => {
  const binary = exec(`build-${mode}`, {
    input: tree,
    argv: ["make", `MODE=${mode}`],
    outputs: ["bin/hello"],
    cache: { tools: ["cc"] },
  })
  await exec(`check-${mode}`, { input: binary, argv: ["./bin/hello", mode] })
  return binary
})
