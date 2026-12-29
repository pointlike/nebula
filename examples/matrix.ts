import { child, map, pipeline } from "@nebula/sdk"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"

const targets = ["x86_64", "aarch64"] as const
type Target = typeof targets[number]

const compile = pipeline("compile", async (source: Artifact, target: Target) => {
  const file = `${target}.o`
  const object = await exec(`compile-${target}`, {
    input: source,
    argv: ["clang", `--target=${target}-linux-gnu`, "-ffreestanding", "-O2", "-c", "checksum.c", "-o", file],
    outputs: [file],
  })
  await exec(`inspect-${target}`, { input: object, argv: ["readelf", "-h", file] })
  return { target, object }
})

export default pipeline("matrix", async () => {
  // One snapshot, two independent histories. Each child receives a reference.
  const source = snapshot(".")
  return map(targets, { concurrency: 2 }, target => child(compile, source, target))
})
