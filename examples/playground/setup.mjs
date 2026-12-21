import { execFile } from "node:child_process"
import { randomBytes } from "node:crypto"
import { copyFile, cp, mkdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { isDeepStrictEqual, promisify } from "node:util"
import { fleet, profiles, queues } from "./profiles.mjs"

const here = import.meta.dirname
const run = promisify(execFile)
const secret = () => randomBytes(24).toString("base64url")
const save = (path, data) => replace(path, JSON.stringify(data, null, 2) + "\n")
const projects = ["storefront", "analytics", "operations", "media"]
const users = ["admin", "alice", "bob", "carol", "dave", "eve"]

async function read(path) {
  try {
    return await readFile(path, "utf8")
  } catch (error) {
    if (error.code !== "ENOENT") throw error
  }
}

async function load(path) {
  const text = await read(path)
  if (text !== undefined) return JSON.parse(text)
}

async function replace(file, text) {
  const tmp = `${file}.${process.pid}`
  await writeFile(tmp, text, { mode: 0o600 })
  await rename(tmp, file)
}

// Keep explicit events (scenario.sh alert) available. Pause both timers and
// completion rules so a manual build or transcode starts just one run.
export async function setQuiet(state, api, quiet) {
  const file = join(state, "quiet.json")
  const paused = await load(file) ?? {}
  const action = quiet ? "pause" : "resume"
  const triggers = (await api("/api/triggers")).filter(t =>
    t.owner === "code" && projects.includes(t.project) && ["interval", "completion"].includes(t.kind))
  let changed = 0
  try {
    for (const trigger of triggers) {
      const { id, version } = trigger
      // Only reverse our own pauses. Dashboard edits advance the version.
      if (quiet ? trigger.paused : !trigger.paused || paused[id] !== version) continue
      await api(`/api/triggers/${id}/${action}`, { version })
      if (quiet) paused[id] = version + 1
      changed++
    }
  } finally {
    if (quiet && changed) await save(file, paused)
  }
  if (!quiet) await rm(file, { force: true })
  return changed
}

// Each project must be self-contained. Copy shared TypeScript *inside* the
// publication root instead of widening import or filesystem permissions.
async function stage(state, profile) {
  const src = join(here, "projects")
  for (const project of projects) {
    const root = join(state, "projects", project)
    await mkdir(root, { recursive: true })
    await copyFile(join(src, project + ".ts"), join(root, "nebula.ts"))
    await cp(join(src, project), join(root, project), { recursive: true })
    await cp(join(src, "shared"), join(root, "shared"), { recursive: true })
    await writeFile(join(root, "shared/profile.ts"), `export const profile = ${JSON.stringify(profile)}\n`)
  }
}

export async function prepare(state, { profile, seed, quiet }) {
  const { speed, rate } = profiles[profile]
  const saved = await load(join(state, "accounts.json"))
  const accounts = saved ?? {
    profile, seed,
    passwords: Object.fromEntries(users.map(name => [name, randomBytes(9).toString("base64url")])),
  }
  if (accounts.profile !== profile || accounts.seed !== seed) {
    throw Error(`Saved playground uses --profile ${accounts.profile} --seed ${accounts.seed}. Run reset.sh before changing either.`)
  }
  if (!saved) await save(join(state, "accounts.json"), accounts)

  const bin = join(state, "nebula")
  console.log("Building the dashboard and local Nebula CLI…")
  try {
    await run("npm", ["run", "build:cli", "--", "-trimpath", "-ldflags=-s -w", "-o", bin], {
      cwd: resolve(here, "../.."),
    })
  } catch (error) {
    // TypeScript writes diagnostics to stdout, which execFile omits from the error.
    if (error.stdout) console.error(error.stdout.trimEnd())
    throw error
  }
  const agents = fleet(profile)
  const env = { NEBULA_TOKEN: secret(), PLAYGROUND_EVENTS: secret() }
  const grants = {}
  for (const agent of agents) {
    if (agent.name === "local") continue
    const tokenEnv = "WORKER_" + agent.name.replaceAll("-", "_").toUpperCase()
    env[tokenEnv] = agent.token = secret()
    grants[agent.name] = { pool: agent.pool, tokenEnv }
  }
  const config = join(state, "coordinator.json")
  await save(config, {
    agents: grants, queues, maxRuns: 128, maxReady: 4096,
    retention: { runs: "6h", logs: "3h", previews: "3h", unusedArtifacts: "6h", keepLast: 5 },
  })
  await save(join(state, "session.json"), { token: env.NEBULA_TOKEN, events: env.PLAYGROUND_EVENTS })
  // The SDK and compiler are part of the executable and of each pipeline's
  // digest. An earlier "ok" marker also needs a one-time refresh.
  const { stdout: buildID } = await run("go", ["tool", "buildid", bin])
  const previous = await read(join(state, "installed"))
  const installed = previous !== undefined
  if (!installed) await stage(state, { name: profile, speed, rate, seed })
  const refresh = installed && previous !== buildID ? projects.map(name => join(state, "projects", name)) : []
  if (refresh.length) console.log("Refreshing saved projects for this Nebula build…")
  return { bin, agents, config, env, source: join(here, "source"), installed, buildID, refresh, accounts, quiet }
}

export function client(state, url, token) {
  async function api(path, body, credential = token) {
    const response = await fetch(url + path, {
      method: body ? "POST" : "GET",
      headers: { Authorization: `Bearer ${credential}`, "Content-Type": "application/json", "X-Nebula-Action": "schedule" },
      body: JSON.stringify(body), redirect: "error", signal: AbortSignal.timeout(15000),
    })
    if (!response.ok) throw Error(`${path}: ${response.status} ${(await response.text()).trim()}`)
    return response.json()
  }
  async function cli(...args) {
    const { stdout } = await run(join(state, "nebula"), args, {
      cwd: state, env: { PATH: process.env.PATH, NEBULA_TOKEN: token, NEBULA_SERVER: url, NEBULA_CONFIG_DIR: state },
    })
    return stdout
  }
  async function launch(pipeline, input, overrides) {
    const { id } = await api(`/api/pipelines/${pipeline}/run`, { previews: true, input, ...overrides })
    console.log(`  ${pipeline.padEnd(24)} ${url}/#${id}`)
    return id
  }
  return { api, cli, launch }
}

async function provision(api, passwords) {
  const edit = change => api("/api/access", change)
  const existing = new Set((await api("/api/access")).accounts.map(a => a.name))
  for (const [user, password] of Object.entries(passwords)) {
    const name = "user:" + user
    const initial = user === "admin" ? { role: "admin", scope: "*" } : {}
    if (!existing.has(name)) await edit({ op: "create", name, password, ...initial })
  }
  async function grant(subject, role, ...scopes) {
    for (const scope of scopes) await edit({ op: "grant", subject, role, scope })
  }
  async function team(key, user, scope, ...roles) {
    const team = "team:" + key
    await edit({ op: "team", name: team })
    await edit({ op: "add", team, name: "user:" + user })
    for (const role of roles) await grant(team, role, scope)
  }
  const general = "pool:general", build = "pool:build", test = "pool:test", analytics = "pool:analytics"
  await team("engineering", "alice", "storefront", "viewer", "logs", "artifacts", "previews")
  await grant("team:engineering", "runner", "storefront/checks", "storefront/integration", "storefront/build")
  await grant("team:engineering", "use", general, build, test)
  await team("data", "bob", "analytics", "runner", "logs", "artifacts", "previews")
  await grant("team:data", "use", general, analytics)
  await team("operations", "carol", "operations", "operator", "logs")
  await grant("team:operations", "viewer", "*")
  await grant("team:operations", "manage", general, build, test, analytics, "pool:media", "pool:production")
  await grant("team:operations", "use", general)
  await grant("user:dave", "viewer", "*")
  await team("releases", "eve", "storefront/deploy", "runner", "signal", "logs", "previews")
  await grant("system:automation", "use", general, build, test, analytics)
  for (const [bot, pools] of Object.entries({
    "ci-bot": [general, build, test],
    "media-worker": [general, "pool:media"],
    "analytics-bot": [general, analytics],
    "production-deployer": [general, "pool:production"],
  })) {
    const name = "service:" + bot
    if (!existing.has(name)) await edit({ op: "create", name })
    await grant(name, "use", ...pools)
  }
}

const identities = {
  "storefront/checks": "ci-bot",
  "storefront/deploy": "production-deployer",
  "analytics/transform": "analytics-bot",
  "media/transcode": "media-worker",
}

async function reconcileRefresh(state, api) {
  const { pipelines, diagnostics } = await api("/api/pipelines")
  if (diagnostics?.length) throw Error(diagnostics.join("\n"))

  // Recompiling a completion callback can advance a paused rule once.
  // An operator must resume AND pause it to leave it paused again.
  const file = join(state, "quiet.json")
  const paused = await load(file)
  if (paused) {
    for (const t of await api("/api/triggers")) {
      if (t.owner === "code" && t.paused && paused[t.id] === t.version - 1) paused[t.id] = t.version
    }
    await save(file, paused)
  }

  // Only move the demo's own delegations across a compiler/SDK change.
  // Never grant a service account to different project code.
  const { boundaries } = await api("/api/access")
  for (const binding of boundaries) {
    const { scope, revision, runAs } = binding
    if (!identities[scope] || runAs !== "service:" + identities[scope]) continue
    const next = pipelines.find(p => `${p.project}/${p.pipeline}` === scope)
    if (!next || next.current === revision) continue
    const path = `/api/pipelines/${scope}`
    const prior = (await api(path)).find(r => r.digest === revision)
    const sources = digest => api(`${path}/sources?revision=${digest}`)
    if (prior?.entry !== next.entry || !isDeepStrictEqual(await sources(revision), await sources(next.current))) {
      console.warn(`${scope}: sources changed; review its service account boundary in Permissions.`)
      continue
    }
    await api("/api/access", { op: "boundary", ...binding, revision: next.current })
  }
}

export async function populate(state, url, setup) {
  const { api, cli, launch } = client(state, url, setup.env.NEBULA_TOKEN)
  if (setup.refresh.length) {
    await reconcileRefresh(state, api)
    await replace(join(state, "installed"), setup.buildID)
  }
  if (setup.installed && setup.quiet) await setQuiet(state, api, true)
  const deadline = Date.now() + 15000
  for (;;) {
    const online = new Set((await api("/api/agents")).filter(a => a.online).map(a => a.id))
    const missing = setup.agents.filter(a => a.enabled && !online.has(a.name))
    if (!missing.length) break
    if (Date.now() > deadline) throw Error(`Agents did not connect: ${missing.map(a => a.name).join(", ")}`)
    await delay(150)
  }
  if (setup.installed) return
  console.log("Creating users, teams, grants and project schedules…")
  await provision(api, setup.accounts.passwords)
  for (const project of projects) {
    const { revisions } = JSON.parse(await cli("publish", join(state, "projects", project)))
    if (setup.quiet) await setQuiet(state, api, true)
    for (const [pipeline, revision] of Object.entries(revisions)) {
      const scope = `${project}/${pipeline}`
      if (identities[scope]) await api("/api/access", {
        op: "boundary", scope, revision, runAs: "service:" + identities[scope],
      })
    }
  }
  if (!setup.quiet) {
    console.log("Starting the first runs:")
    for (const pipeline of ["media/transcode", "storefront/checks", "operations/health", "analytics/transform",
      "media/thumbnails", "storefront/build", "analytics/reports", "storefront/deploy"]) {
      await launch(pipeline)
    }
  }
  await replace(join(state, "installed"), setup.buildID)
}
