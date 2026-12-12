import { execFileSync } from "node:child_process"
import { copyFileSync, mkdirSync, mkdtempSync, renameSync, rmSync } from "node:fs"
import { join, resolve } from "node:path"
import { archive, jobLimits, recipe, verify, type Command } from "./recipe.ts"

const [source, destination, jobs = jobLimits.default] = process.argv.slice(2)
if (!source || !destination || process.argv.length > 5) {
  throw new Error("Usage: node examples/linux/native.ts SOURCE_DIR NEW_OUTPUT_DIR [JOBS]")
}
const stages = recipe(Number(jobs))
const output = resolve(destination)
mkdirSync(output, { mode: 0o700 })
const tmp = mkdtempSync(join(output, ".native-"))
const work = join(tmp, "workspace")

// Match the host runner: no inherited MAKEFLAGS, toolchain overrides or caches.
function run(name: string, [file, ...args]: Command, cwd: string) {
  const start = performance.now()
  execFileSync(file, args, {
    cwd, stdio: "inherit", env: { PATH: process.env.PATH, HOME: tmp, TMPDIR: tmp },
  })
  console.error(`${name}: ${((performance.now() - start) / 1000).toFixed(3)}s`)
}

try {
  mkdirSync(work)
  copyFileSync(join(source, archive), join(work, archive))
  for (const [name, argv] of stages) run(name, argv, work)
  renameSync(join(work, "images"), join(output, "images"))
  run("verify-images", verify, output)
} finally {
  rmSync(tmp, { recursive: true, force: true })
}
