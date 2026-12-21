import { spawnSync } from "node:child_process"
import { createHash } from "node:crypto"
import { existsSync, readFileSync, writeFileSync } from "node:fs"

function run(bin, ...args) {
  const { error, status } = spawnSync(bin, args, { stdio: "inherit" })
  if (error) throw error
  if (status !== 0) process.exit(status ?? 1)
}

// Keep repeated builds (including Playground restarts) from reinstalling the
// entire dependency tree. A fresh checkout or changed manifest runs npm ci.
const stamp = "web/node_modules/.nebula-install"
const key = createHash("sha256")
  .update(`${process.platform}/${process.arch}/${process.versions.modules}`)
  .update(readFileSync("web/package.json"))
  .update(readFileSync("web/package-lock.json"))
  .digest("hex")

const npm = process.env.npm_execpath ? [process.execPath, process.env.npm_execpath] : ["npm"]
if (!existsSync(stamp) || readFileSync(stamp, "utf8") !== key) {
  run(...npm, "--prefix", "web", "ci", "--include=dev", "--ignore-scripts", "--no-audit", "--no-fund")
  writeFileSync(stamp, key)
}

// Always rebuild the assets before Go resolves //go:embed.
run(...npm, "--prefix", "web", "run", "build")
const flags = process.argv.slice(2)
if (flags[0] !== "--dashboard-only") {
  run("go", "build", ...flags, "./cmd/nebula")
}
