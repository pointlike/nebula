import { execFile, spawn } from "node:child_process"
import { once } from "node:events"
import { createWriteStream, mkdirSync, readdirSync, readFileSync } from "node:fs"
import { join } from "node:path"
import { createInterface } from "node:readline"
import { promisify } from "node:util"
import { listen, state } from "./channel.mjs"

export { control, state } from "./channel.mjs"

const run = promisify(execFile)
const baseEnv = { PATH: process.env.PATH, HOME: state, NEBULA_CONFIG_DIR: state, GOMAXPROCS: "2" }
const capacity = ({ slots, labels }) => ["--cpu", String(slots), "--slots", String(slots), "--labels", labels.join(",")]

// A hard-killed agent cannot cancel exec steps itself. Nebula puts each command
// in its own process group. Freeze our child while identifying its direct command
// groups, and only signal groups in the private session created by spawn.
function hardKill(child) {
  if (!child.kill("SIGSTOP")) return
  try {
    const tasks = `/proc/${child.pid}/task`
    for (const tid of readdirSync(tasks)) {
      const children = procFile(`${tasks}/${tid}/children`)
      for (const id of children.match(/\d+/g) ?? []) {
        const stat = procFile(`/proc/${id}/stat`)
        const [, parent, group, session] = stat.slice(stat.lastIndexOf(")") + 2).split(" ")
        if (Number(parent) === child.pid && Number(session) === child.pid && group === id && Number(id) > 1) {
          try { process.kill(-Number(id), "SIGKILL") } catch (error) {
            if (error.code !== "ESRCH") throw error
          }
        }
      }
    }
  } catch (error) {
    if (!["ENOENT", "ESRCH"].includes(error.code)) console.error(error.message)
  } finally {
    child.kill("SIGKILL")
  }
}

// A short command can finish while we enumerate another worker thread.
function procFile(path) {
  try { return readFileSync(path, "utf8") } catch (error) {
    if (error.code === "ENOENT" || error.code === "ESRCH") return ""
    throw error
  }
}

function launch({ bin, name, args, env, online, signal, onExit }) {
  if (signal.aborted) throw Error("Playground stopping")
  const logPath = join(state, "logs", `${name}.log`)
  const child = spawn(bin, args, {
    cwd: state, env: { ...baseEnv, ...env }, detached: true, stdio: ["ignore", "ignore", "pipe"],
  })
  const log = createWriteStream(logPath, { mode: 0o600 })
  const started = Promise.withResolvers()
  const closed = Promise.withResolvers()
  let expected = false, connected = false, size = 0, last = ""
  const cancel = () => started.reject(Error("Playground stopping"))
  signal.addEventListener("abort", cancel)
  const timeout = setTimeout(() => started.reject(Error(`${name} timed out; see ${logPath}`)), 45000)
  child.on("error", error => started.reject(error))
  log.on("error", error => started.reject(error))
  createInterface({ input: child.stderr }).on("line", line => {
    last = line
    size += Buffer.byteLength(line) + 1
    if (size <= 2 * 1024 * 1024) log.write(line + "\n")
    const match = !connected && online.exec(line)
    if (match) {
      connected = true
      started.resolve(match[1])
    }
  })
  child.once("close", (code, reason) => {
    log.end()
    closed.resolve()
    const error = Error(`${name} exited (${reason ?? code}): ${last || logPath}`)
    started.reject(error)
    onExit(connected && !expected ? error : null)
  })
  return {
    started: started.promise.finally(() => {
      clearTimeout(timeout)
      signal.removeEventListener("abort", cancel)
    }),
    async stop(force = false) {
      expected = true
      if (force) hardKill(child)
      else child.kill("SIGTERM")
      const fallback = setTimeout(() => hardKill(child), 6000)
      await closed.promise
      clearTimeout(fallback)
    },
  }
}

function fleet({ bin, config, env, agents, source, refresh }, lifetime) {
  const local = agents.find(a => a.name === "local")
  const workers = new Map()
  const previous = new Set()
  let coordinator, url

  async function cli(...args) {
    const { stdout } = await run(bin, [...args, "--server", url], {
      cwd: state, env: { ...baseEnv, NEBULA_TOKEN: env.NEBULA_TOKEN }, timeout: 5000,
    })
    return stdout
  }

  async function startAgent(agent) {
    const { name, token } = agent
    if (workers.has(name)) throw Error(`${name} is already running`)
    // An idle disconnected session can be replaced immediately under a drain.
    // Preserve operator holds and let Nebula fence any in-flight work.
    const drain = previous.has(name) && !JSON.parse(await cli("agent", "inspect", name, "--json")).manualDrain
    if (drain) await cli("drain", name)
    try {
      const worker = launch({
        bin, name, signal: lifetime.signal, env: { NEBULA_AGENT_TOKEN: token },
        args: [
          "agent", "--connect", url, "--name", name, "--dir", join(state, "agents", name),
          "--allow-exec", ...capacity(agent),
        ],
        online: /^Agent \S+ connected to /,
        onExit(error) {
          workers.delete(name)
          if (error) console.error(error.message)
        },
      })
      workers.set(name, worker)
      try {
        await worker.started
        previous.add(name)
      } catch (error) {
        await worker.stop()
        throw error
      }
    } finally {
      if (drain) await cli("undrain", name)
    }
  }

  async function agent(action, name) {
    const target = agents.find(a => a.name === name)
    if (!target) throw Error(`Unknown agent: ${name}`)
    if (action === "drain" || action === "resume") {
      await cli(action === "drain" ? "drain" : "undrain", name)
    } else if (target === local) {
      throw Error("local is embedded in the coordinator; use drain or resume")
    } else if (action === "start") {
      await startAgent(target)
    } else {
      const worker = workers.get(name)
      if (!worker) throw Error(`${name} is not running`)
      await worker.stop(action === "kill")
    }
    return `${name}: ${action}`
  }

  async function scale(pool, count) {
    const members = agents.filter(a => a !== local && a.pool === pool)
    if (!members.length) throw Error(`Unknown worker pool: ${pool}`)
    if (!/^\d+$/.test(count) || Number(count) > members.length) {
      throw Error(`Expected a count between 0 and ${members.length} for ${pool}`)
    }
    const online = members.filter(a => workers.has(a.name))
    const change = Number(count) - online.length
    const operations = change < 0
      ? online.slice(change).map(a => workers.get(a.name).stop())
      : members.filter(a => !workers.has(a.name)).slice(0, change).map(startAgent)
    const failed = (await Promise.allSettled(operations)).find(result => result.status === "rejected")
    if (failed) throw failed.reason
    return `${pool}: ${count} workers`
  }

  return {
    async boot(port) {
      if (!env.NEBULA_TOKEN) throw Error("Playground requires a private coordinator token")
      mkdirSync(join(state, "logs"), { recursive: true })
      // Only trust this child's post-bind announcement, including for port 0.
      coordinator = launch({
        bin, name: "coordinator", signal: lifetime.signal, env: { ...env, GOMAXPROCS: "4" },
        args: [
          "serve", "--listen", `127.0.0.1:${port}`, "--config", config, "--db", join(state, "runs.db"),
          // Load saved projects before overdue timers can launch stale revisions.
          ...refresh.flatMap(dir => ["--project", dir]),
          "--artifacts", join(state, "objects"), "--allow-read", source, "--allow-exec", "--timeout", "1h",
          "--shutdown-grace", "1s", "--record-simulation", "--metrics", "--export-app-metrics",
          ...capacity(local),
        ],
        online: /^Nebula coordinator: (http:\/\/127\.0\.0\.1:\d+)$/,
        onExit(error) {
          if (error) lifetime.abort(error)
        },
      })
      url = await coordinator.started
      await Promise.all(agents.filter(a => a !== local && a.enabled).map(startAgent))
      return url
    },
    async change(command, args) {
      if (command === "scale" && args.length === 2) return scale(...args)
      if (command === "agent" && args.length === 2 && ["start", "stop", "kill", "drain", "resume"].includes(args[0])) {
        return agent(...args)
      }
      throw Error("Usage: agent.sh start|stop|kill|drain|resume NAME or scale.sh POOL COUNT")
    },
    async stop() {
      // Keep workers connected while the coordinator drains accepted work.
      await coordinator?.stop()
      await Promise.all([...workers.values()].map(worker => worker.stop()))
    },
  }
}

export async function start({ port = 7331, duration }, prepare, ready) {
  const lifetime = new AbortController()
  const { signal } = lifetime
  const finished = Promise.withResolvers()
  let service, url, pending, timer
  const interrupt = () => lifetime.abort(null)
  const close = await listen(async (command, args) => {
    if (command === "stop") {
      interrupt()
      await finished.promise
      return
    }
    if (!url || signal.aborted) throw Error("Playground is not ready")
    if (command === "url") return url
    if (pending) throw Error("Another fleet change is in progress")
    try {
      pending = service.change(command, args)
      return await pending
    } finally {
      pending = null
    }
  })
  const signals = ["SIGINT", "SIGTERM", "SIGHUP"]
  for (const name of signals) process.on(name, interrupt)
  try {
    const setup = await prepare()
    if (signal.aborted) return
    service = fleet(setup, lifetime)
    const origin = await service.boot(port)
    if (!signal.aborted) await ready(origin, setup)
    url = origin
    if (duration > 0) timer = setTimeout(interrupt, duration * 1000)
    if (!signal.aborted) await once(signal, "abort")
  } catch (error) {
    if (!signal.aborted) throw error
  } finally {
    interrupt()
    clearTimeout(timer)
    await pending?.catch(() => {})
    await service?.stop()
    close()
    finished.resolve()
    for (const name of signals) process.off(name, interrupt)
  }
  if (signal.reason) throw signal.reason
}
