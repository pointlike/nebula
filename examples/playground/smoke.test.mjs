// Opt in with: node --test examples/playground/smoke.test.mjs
import assert from "node:assert/strict"
import { execFile, spawn } from "node:child_process"
import { once } from "node:events"
import { cp, lstat, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { createInterface } from "node:readline"
import { test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { pathToFileURL } from "node:url"
import { promisify } from "node:util"
import { client } from "./setup.mjs"

test("recover a dead control socket without stealing a live one or erasing history", async t => {
  const cwd = await mkdtemp(join(import.meta.dirname, "../.playground-test-"))
  t.after(() => rm(cwd, { force: true, recursive: true }))
  const path = join(cwd, "channel.mjs")
  await cp(join(import.meta.dirname, "channel.mjs"), path)
  const { control, listen, state } = await import(pathToFileURL(path))
  const socket = join(state, "control.sock")
  const history = join(state, "runs.db")
  async function abandon() {
    await promisify(execFile)(process.execPath, ["--input-type=module", "-e", `
      import { listen } from "./channel.mjs"
      await listen(() => {})
      process.exit(0)
    `], { cwd })
    assert.ok((await lstat(socket)).isSocket())
  }
  await abandon()
  await writeFile(history, "keep")
  const url = "http://127.0.0.1:7331"
  const close = await listen(() => url)
  try {
    await assert.rejects(listen(() => {}), /already running at http:\/\/127.0.0.1:7331/)
    assert.equal(await control("url", []), url)
  } finally {
    close()
  }
  await abandon()
  await control("stop", [])
  await assert.rejects(lstat(socket), { code: "ENOENT" })
  assert.equal(await readFile(history, "utf8"), "keep")
  await writeFile(socket, "not a socket")
  await assert.rejects(listen(() => {}), /Invalid playground control socket/)
  assert.equal(await readFile(socket, "utf8"), "not a socket")
})

async function until(description, check) {
  const end = Date.now() + 45000
  do {
    if (await check()) return
    await delay(250)
  } while (Date.now() < end)
  assert.fail(`Timed out: ${description}`)
}

async function startFleet(t, ...flags) {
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
  async function start(env = process.env) {
    if (child) {
      await cmd("stop")
      assert.equal((await closed)[0], 0)
    }
    child = spawn("./start.sh", ["--port", "0", "--profile", "quick", "--duration", "2m", ...flags], {
      cwd, env, stdio: ["ignore", "pipe", "inherit"],
    })
    closed = once(child, "close")
    let url
    for await (const line of createInterface({ input: child.stdout })) {
      if (line.startsWith("http://127.0.0.1:")) url = new URL(line).origin
      if (line.includes("Automatic stop after")) break
    }
    assert.ok(url, "launcher exited before reporting its origin")
    const { passwords } = JSON.parse(await readFile(join(state, "accounts.json"), "utf8"))
    async function login(name) {
      const { secret } = await client(state, url, "").api("/auth/login", { name, password: passwords[name], cli: true })
      return client(state, url, secret).api
    }
    return { api: await login("admin"), login, cmd, closed, state, restart: start }
  }
  return start()
}

test("a rebuilt SDK refreshes saved pipelines, service pins and quiet holds without reseeding", async t => {
  const { api, cmd, state, restart } = await startFleet(t, "--quiet")
  const catalog = async api => new Map((await api("/api/pipelines")).pipelines
    .map(p => [`${p.project}/${p.pipeline}`, p.current]))
  const passed = async (api, id) => (await api("/api/runs")).runs.find(r => r.id === id)?.status === "passed"
  const before = await catalog(api)
  const { id } = await api("/api/pipelines/analytics/ingest/run", {})
  await until("original ingest", () => passed(api, id))
  // Both completion rules will be recompiled, but this hold now belongs to the operator.
  for (const action of ["resume", "pause"]) {
    const { id, version } = (await api("/api/triggers")).find(t => t.name === "publish")
    await api(`/api/triggers/${id}/${action}`, { version })
  }

  // Change the real embedded SDK in an isolated Go build, not the checkout.
  const sdk = join(import.meta.dirname, "../../internal/orchestration/sdk.ts")
  const copy = join(state, "updated-sdk.ts")
  const overlay = join(state, "overlay.json")
  await writeFile(copy, await readFile(sdk, "utf8") + "\nglobalThis.__playgroundUpgrade = true\n")
  await writeFile(overlay, JSON.stringify({ Replace: { [sdk]: copy } }))
  const { api: updated } = await restart({ ...process.env, GOFLAGS: `-overlay=${overlay}` })
  const after = await catalog(updated)
  assert.equal(after.size, 16)
  for (const [scope, digest] of before) assert.notEqual(after.get(scope), digest, scope)
  assert.deepEqual((await updated("/api/runs")).runs.map(r => r.id), [id])
  const { boundaries } = await updated("/api/access")
  assert.equal(boundaries.length, 4)
  for (const b of boundaries) assert.equal(b.revision, after.get(b.scope))
  const { id: run } = await updated("/api/pipelines/storefront/checks/run", {})
  await until("upgraded checks", () => passed(updated, run))
  assert.equal((await updated(`/api/run?id=${run}`)).runAs, "service:ci-bot")
  await cmd("scenario", "resume")
  assert.deepEqual((await updated("/api/triggers")).filter(t => t.paused).map(t => t.name), ["publish"])
})

test("quiet mode runs only what I launch and preserves independent trigger holds", async t => {
  const { api, cmd } = await startFleet(t, "--quiet")
  const triggers = () => api("/api/triggers")
  const runs = async () => (await api("/api/runs")).runs
  assert.equal((await api("/api/pipelines")).pipelines.length, 16)
  assert.deepEqual((await triggers()).filter(t => !t.paused).map(t => t.name), ["lagAlert"])
  assert.deepEqual(await runs(), [])
  const { stdout } = await cmd("scenario", "run", "storefront/build")
  const id = stdout.trim().split("#").at(-1)
  await until("one manual build", async () => (await runs()).find(r => r.id === id)?.status === "passed")
  assert.deepEqual((await runs()).map(r => r.pipeline), ["build"])

  // An operator can independently resume and pause a rule during quiet mode.
  const edit = async action => {
    const { id, version } = (await triggers()).find(t => t.name === "health")
    await api(`/api/triggers/${id}/${action}`, { version })
  }
  await edit("resume")
  await edit("pause")
  await cmd("scenario", "quiet")
  await cmd("scenario", "resume")
  assert.deepEqual((await triggers()).filter(t => t.paused).map(t => t.name), ["health"])
  await cmd("scenario", "quiet")
  await cmd("scenario", "resume")
  assert.deepEqual((await triggers()).filter(t => t.paused).map(t => t.name), ["health"])
})

test("start a private fleet, sign in, release a canary and clear media pressure", async t => {
  const { api, login, cmd, closed, state } = await startFleet(t)
  await assert.rejects(cmd("start", "--port", "0"), /already running/)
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
