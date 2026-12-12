import { child, input, map, pipeline } from "@nebula/sdk"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"
import { readText } from "@nebula/sdk/steps"

// Plan before dispatch: a bad graph must not start even the first wave.
function plan(text: string, changed: string) {
  if (text.length > 65536) throw Error("Dependency map too large")
  const graph: unknown = JSON.parse(text)
  if (!graph || typeof graph !== "object" || Array.isArray(graph)) throw Error("Expected a dependency map")
  const entries = Object.entries(graph)
  if (entries.length > 32) throw Error("At most 32 packages")
  const names = new Set(Object.keys(graph))
  if (!names.has(changed)) throw Error("Unknown changed package")
  const pending = new Map<string, string[]>()
  for (const [name, deps] of entries) {
    if (!/^[a-z][a-z0-9-]{0,39}$/.test(name) || !Array.isArray(deps) || deps.length > 32) {
      throw Error("Invalid package")
    }
    if (deps.some(dep => !names.has(dep))) throw Error(`Unknown dependency of ${name}`)
    pending.set(name, deps)
  }

  const affected = new Set([changed])
  const waves: string[][] = []
  while (pending.size) {
    const ready = [...pending].filter(([, deps]) => deps.every(dep => !pending.has(dep)))
    if (!ready.length) throw Error("Dependency cycle")
    const wave: string[] = []
    for (const [name, deps] of ready) {
      pending.delete(name)
      if (affected.has(name) || deps.some(dep => affected.has(dep))) {
        affected.add(name)
        wave.push(name)
      }
    }
    if (wave.length) waves.push(wave)
  }
  return waves
}

export const checkPackage = pipeline("check-package", async (tree: Artifact, name: string) => {
  await exec(`test-${name}`, { input: tree, argv: ["node", `${name}/test.mjs`] })
  return name
})

export default pipeline("ci", async ({ changed }) => {
  const waves = plan(await readText(), changed)
  const tree = snapshot()
  const tested: string[] = []
  for (const wave of waves) {
    tested.push(...await map(wave, { concurrency: 2 }, name => child(checkPackage, tree, name)))
  }
  return { changed, tested }
}, {
  inputs: { changed: input.string({ default: "money" }) },
})
