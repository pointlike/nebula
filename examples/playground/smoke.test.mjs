// Opt in with: node --test examples/playground/smoke.test.mjs
import assert from "node:assert/strict"
import { execFile, spawn } from "node:child_process"
import { once } from "node:events"
import { cp, mkdtemp, readFile, rm } from "node:fs/promises"
import { join } from "node:path"
import { createInterface } from "node:readline"
import { test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { promisify } from "node:util"
import { client } from "./setup.mjs"

async function until(description, check) {
  const end = Date.now() + 45000
  do {
    if (await check()) return
    await delay(250)
  } while (Date.now() < end)
  assert.fail(`Timed out: ${description}`)
}

test("start a private fleet, sign in, release a canary and clear media pressure", async t => {
  // Keep the relative path to the Go module, but never touch someone's live fleet.
  const cwd = await mkdtemp(join(import.meta.dirname, "../.playground-test-"))
  let child, closed
  t.after(async () => {
    child?.kill("SIGTERM")
    await closed
    await rm(cwd, { force: true, recursive: true })
  })
  const state = join(cwd, ".state")
  await cp(import.meta.dirname, cwd, {
    recursive: true, filter: path => path !== join(import.meta.dirname, ".state"),
  })
  const cmd = (script, ...args) => promisify(execFile)(`./${script}.sh`, args, { cwd, timeout: 60000 })
  child = spawn("./start.sh", ["--port", "0", "--profile", "quick", "--duration", "2m"], {
    cwd, stdio: ["ignore", "pipe", "inherit"],
  })
  closed = once(child, "close")
  let url
  for await (const line of createInterface({ input: child.stdout })) {
    if (line.startsWith("http://127.0.0.1:")) url = new URL(line).origin
    if (line.includes("Automatic stop after")) break
  }
  assert.ok(url, "launcher exited before reporting its origin")
  await assert.rejects(cmd("start", "--port", "0"), /already running/)
  const { passwords } = JSON.parse(await readFile(join(state, "accounts.json"), "utf8"))
  async function login(name) {
    const { secret } = await client(state, url, "").api("/auth/login", { name, password: passwords[name], cli: true })
    return client(state, url, secret).api
  }
  const api = await login("admin")
  const review = await login("eve")
  assert.equal((await api("/api/pipelines")).pipelines.length, 16)
  assert.equal((await api("/api/agents")).filter(a => a.online).length, 4)
  assert.equal((await review("/api/pipelines")).pipelines.length, 1)
  await assert.rejects(review("/api/pipelines/storefront/checks/run", {}), /404/)
  const releases = async () => (await review("/api/runs?project=storefront&pipeline=deploy")).runs
  await until("pending approval", async () => (await releases())[0]?.status === "waiting")
  const [{ id }] = await releases()
  await review("/api/signal", { run: id, name: "approval", key: "v1", data: "approve", id: "smoke" })
  await until("deployment", async () => (await releases())[0]?.status === "passed")
  const release = await api("/api/run?id=" + id)
  assert.equal(release.runAs, "service:production-deployer")
  assert.equal(release.invocations.find(i => i.name === "promote").agent, "deploy-01")

  const media = async () => (await api("/api/cluster")).queues.find(q => q.name === "media")
  await until("encoder backlog", async () => (await media()).waiting > 0)
  await cmd("scale", "media", "2")
  await until("concurrent encoders", async () => {
    const queue = await media()
    return queue.running === 2 && queue.waiting === 0
  })
  await until("first clip", async () => (await api("/api/runs?project=media&pipeline=transcode"))
    .runs.some(r => r.status === "passed"))
  await cmd("stop")
  assert.equal((await closed)[0], 0)
  await cmd("reset")
  await assert.rejects(readFile(join(state, "accounts.json")), { code: "ENOENT" })
})
