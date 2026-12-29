import { child, input, map, pipeline } from "@nebula/sdk"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"

// Plan before dispatch: a bad graph must not start even the first wave.
function plan(packages: { name: string, deps: string[] }[], changed: string) {
  const pending = new Map(packages.map(({ name, deps }) => [name, deps]))
  if (pending.size !== packages.length) throw Error("Duplicate package")
  if (!pending.has(changed)) throw Error("Unknown changed package")
  for (const [name, deps] of pending) {
    if (deps.some(dep => !pending.has(dep))) throw Error(`Unknown dependency of ${name}`)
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

export default pipeline("ci", async ({ changed, packages }) => {
  const waves = plan(packages, changed)
  const tree = snapshot(".")
  const tested: string[] = []
  for (const wave of waves) {
    tested.push(...await map(wave, { concurrency: 2 }, name => child(checkPackage, tree, name)))
  }
  return { changed, tested }
}, {
  inputs: {
    changed: input.string({ default: "money" }),
    packages: input.array(input.object({
      name: input.string({ pattern: "^[a-z][a-z0-9-]{0,39}$" }),
      deps: input.array(input.string({ maxLength: 40 }), { maxItems: 32, default: [] }),
    }), {
      maxItems: 32,
      default: [
        { name: "money" }, { name: "cart", deps: ["money"] },
        { name: "tax", deps: ["money"] }, { name: "receipt", deps: ["cart", "tax"] },
      ],
    }),
  },
})
