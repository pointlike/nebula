import assert from "node:assert/strict"
import { execFileSync } from "node:child_process"
import { createHash } from "node:crypto"
import {
  copyFileSync, cpSync, existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync,
  realpathSync, rmSync, writeFileSync,
} from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { buildCLI, buildDashboard, packSDK } from "../examples/self.ts"
import pkg from "../package.json" with { type: "json" }

const root = resolve(import.meta.dirname, "..")
const { version } = pkg
const sdk = `nebula-sdk-${version}.tgz`
const artifacts = ["nebula", sdk]
const sha256 = data => createHash("sha256").update(data).digest("hex")

function run(cwd, [file, ...args], env, stdout = "inherit") {
  return execFileSync(file, args, { cwd, env, encoding: "utf8", stdio: ["ignore", stdout, "inherit"] })
}

// Include current work (also new, non-ignored sources). Never snapshot the
// checkout: it can contain databases, dependency trees and the artifact store.
function stage(dir) {
  const paths = run(root, [
    "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--exclude=node_modules/", "--",
    "go.mod", "go.sum", "cmd", "internal", "benchmarks", "examples", "sdk",
    "package.json", "package-lock.json", "tsconfig.json", "scripts/build-sdk.mjs", "scripts/build-cli.mjs",
    "web/package.json", "web/package-lock.json", "web/index.html", "web/tsconfig.json", "web/vite.config.ts",
    "web/src", "web/public", "web/logs", "web/fonts", "web/test",
    ":(exclude)internal/dashboard/dist",
  ], process.env, "pipe")
  for (const path of paths.split("\0")) {
    if (!path || path.split("/").some(part => part === ".git" || part === "node_modules")) continue
    const source = join(root, path)
    const stat = lstatSync(source, { throwIfNoEntry: false })
    if (!stat) continue // tracked but removed in the working tree
    if (!stat.isFile() || realpathSync(source) !== source) {
      throw new Error(`Expected a regular source file without symlinks: ${path}`)
    }
    const dest = join(dir, path)
    mkdirSync(dirname(dest), { recursive: true })
    copyFileSync(source, dest)
  }
}

function smoke(dir, release, env) {
  const cli = join(release, "nebula")
  const project = join(dir, "starter")
  // Neither Node nor a previous install of Nebula is needed to run a starter.
  const bare = { ...env, PATH: release }
  const manifest = JSON.parse(run(dir, [cli, "version", "--json"], bare, "pipe"))
  assert.equal(manifest.version, version, "CLI and SDK versions differ")
  run(dir, [cli, "init", "starter"], bare)
  run(project, [cli, "check"], bare)
  const [pipeline] = JSON.parse(run(project, [cli, "describe", "--json"], bare, "pipe"))
  assert.equal(pipeline.entry, "build.ts")
  const preview = JSON.parse(run(project, [cli, "dev", "build.ts", "--fixtures", "fixtures.json", "--json"], bare, "pipe"))
  assert.equal(preview.output.lines, 2)
  const result = run(project, [cli, "run", "build.ts"], bare, "pipe")
  assert.deepEqual(JSON.parse(result), { lines: 1, digest: sha256("Hello, Nebula!") })

  const starter = JSON.parse(readFileSync(join(project, "package.json"), "utf8"))
  assert.equal(starter.devDependencies["@nebula/sdk"], version, "starter SDK version")
  // Seed the starter's tool versions so installing the tarball needs no registry.
  copyFileSync(join(dir, "source/package-lock.json"), join(project, "package-lock.json"))
  run(project, [
    "npm", "install", "--offline", "--ignore-scripts", "--no-audit", "--no-fund", "--save-dev", join(release, sdk),
  ], env)
  run(project, ["npm", "run", "check"], env)
  run(project, ["npm", "test"], env)
}

function release(dir, destination) {
  const source = join(dir, "source")
  const bootstrap = join(dir, "bootstrap")
  const cli = join(bootstrap, "out/nebula")
  const exported = join(dir, "exported")
  const out = join(exported, "out")
  const objects = join(dir, "objects")
  stage(source)
  cpSync(source, bootstrap, { recursive: true })

  const go = { GOTOOLCHAIN: "local", GOWORK: "off", CGO_ENABLED: "0" }
  const caches = run(root, ["go", "env", "-json", "GOCACHE", "GOMODCACHE"], { ...process.env, ...go }, "pipe")
  const { GOCACHE, GOMODCACHE } = JSON.parse(caches)
  const npm = run(root, ["npm", "config", "get", "cache"], process.env, "pipe").trim()
  const env = {
    PATH: process.env.PATH, HOME: dir, TMPDIR: dir,
    ...go, GOCACHE, GOMODCACHE, GOPROXY: process.env.GOPROXY,
    npm_config_cache: npm, npm_config_offline: process.env.npm_config_offline,
  }
  console.log("Bootstrapping the dashboard, CLI and SDK")
  // Even go list needs the embedded dashboard to exist.
  run(bootstrap, buildDashboard, env)
  // Warm test-only modules as well as dependencies of the CLI.
  run(bootstrap, ["go", "list", "-mod=readonly", "-deps", "-test", "./..."], env, "ignore")
  run(bootstrap, buildCLI, env)
  run(bootstrap, ["npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund"], env)
  run(bootstrap, packSDK, env)

  console.log("Building and testing with Nebula")
  const input = JSON.stringify({ go: GOCACHE, modules: GOMODCACHE, npm })
  const grants = ["--allow-exec", "--source", source, "--artifacts", objects, "--input", input]
  run(source, [cli, "check", ...grants, "examples/self.ts"], env)
  const result = run(source, [cli, "run", "--timeout", "15m", ...grants, "examples/self.ts"], env, "pipe")
  run(dir, [cli, "export", "--artifacts", objects, JSON.parse(result).digest, exported], env)

  const sums = artifacts.map(file => {
    const hash = sha256(readFileSync(join(out, file)))
    assert.equal(hash, sha256(readFileSync(join(bootstrap, "out", file))), `non-reproducible ${file}`)
    return `${hash}  ${file}\n`
  })
  console.log("Checking fresh installs")
  smoke(dir, out, env)
  const label = version + "\n"
  sums.push(`${sha256(label)}  VERSION\n`)
  mkdirSync(destination)
  try {
    for (const file of artifacts) copyFileSync(join(out, file), join(destination, file))
    writeFileSync(join(destination, "VERSION"), label)
    writeFileSync(join(destination, "SHA256SUMS"), sums.join(""))
  } catch (error) {
    rmSync(destination, { recursive: true, force: true })
    throw error
  }
  console.log(`Nebula ${version} in ${destination}\n${sums.join("")}`)
}

if (process.argv.length !== 3) throw new Error("Usage: node scripts/release.mjs NEW_DIRECTORY")
const destination = resolve(process.argv[2])
if (existsSync(destination)) throw new Error(`Output already exists: ${destination}`)
const dir = mkdtempSync(join(realpathSync(tmpdir()), "nebula-release-"))
try {
  release(dir, destination)
} finally {
  rmSync(dir, { recursive: true, force: true })
}
