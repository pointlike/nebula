import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { test } from "node:test"
import { fileURLToPath } from "node:url"

test("the packed SDK works in a standalone ESM project", t => {
  const cwd = mkdtempSync(join(tmpdir(), "nebula-sdk-"))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  const npm = (...args) => execFileSync(process.execPath, [
    process.env.npm_execpath, "--offline", "--cache", join(cwd, "cache"), ...args,
  ], { cwd, encoding: "utf8" })

  const [pack] = JSON.parse(npm("pack", resolve("dist"), "--json"))
  for (const { path } of pack.files) {
    assert.match(path, /^(LICENSE|README\.md|package\.json|(sdk|internal\/orchestration)\/[\w-]+\.(js|d\.ts))$/)
  }
  cpSync("scripts/consumer", cwd, { recursive: true })
  writeFileSync(join(cwd, "package.json"), JSON.stringify({ private: true, type: "module" }))
  npm("install", "--no-audit", "--no-fund", "--ignore-scripts", `./${pack.filename}`)
  const sdk = join(cwd, "node_modules/@nebula/sdk")
  assert.equal(JSON.parse(readFileSync(join(sdk, "package.json"))).license, "MIT")
  assert.deepEqual(readFileSync(join(sdk, "LICENSE")), readFileSync("LICENSE"))

  // Use the repo compiler, but resolve all imports from the installed tarball.
  const tsc = fileURLToPath(import.meta.resolve("typescript/bin/tsc"))
  for (const [module, moduleResolution] of [["NodeNext", "NodeNext"], ["ESNext", "Bundler"]]) {
    // Emitting the consumer's own declarations also catches inferred types
    // that can only be named by reaching into private SDK modules.
    const options = {
      strict: true, target: "ES2021", types: [], verbatimModuleSyntax: true,
      module, moduleResolution, declaration: true,
    }
    for (const [entry, lib] of [["pipeline.ts", ["ES2021"]], ["run.ts", ["ES2021", "DOM"]]]) {
      const config = { compilerOptions: { ...options, lib }, files: [entry] }
      writeFileSync(join(cwd, "tsconfig.json"), JSON.stringify(config))
      execFileSync(process.execPath, [tsc, "-p", "."], { cwd, stdio: "inherit" })
      const declarations = readFileSync(join(cwd, entry.replace(/\.ts$/, ".d.ts")), "utf8")
      assert.doesNotMatch(declarations, /node_modules|internal\/orchestration/)
    }
  }
  execFileSync(process.execPath, ["run.js"], { cwd, stdio: "inherit" })
})
