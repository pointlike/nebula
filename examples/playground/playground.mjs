import { readFile } from "node:fs/promises"
import { randomUUID } from "node:crypto"
import { join } from "node:path"
import { parseArgs } from "node:util"
import { profiles } from "./profiles.mjs"
import { control, start, state } from "./runtime.mjs"
import { client, populate, prepare, setQuiet } from "./setup.mjs"

const usage = `Nebula Playground
  ./start.sh [--quiet] [--profile standard|quick|busy|chaos] [--port 7331] [--duration 30m] [--seed 42]
  ./stop.sh                         Stop and keep local history
  ./reset.sh                        Stop and remove this playground's state
  ./agent.sh start|stop|kill|drain|resume NAME
  ./scale.sh POOL COUNT
  ./scenario.sh quiet|resume         Pause or restore automatic runs
  ./scenario.sh run PROJECT/PIPELINE [INPUT_JSON]
  ./scenario.sh hotfix|burst|large|broken-ci|alert|retry|failure|timeout|deploy|rollback
  ./scenario.sh approve|reject RUN [VERSION]
  ./scenario.sh simulate|history [capacity|frequency|remove|outage]`

function options(args) {
  const { values } = parseArgs({ args, options: {
    quiet: { type: "boolean", default: false },
    profile: { type: "string", default: "standard" }, seed: { type: "string", default: "42" },
    duration: { type: "string", default: "30m" }, port: { type: "string", default: "7331" },
  } })
  const { profile } = values
  if (!Object.hasOwn(profiles, profile)) throw Error("Unknown profile. Choose " + Object.keys(profiles).join(", "))
  function number(name, max) {
    const n = Number(values[name])
    if (!/^\d+$/.test(values[name]) || n > max) throw Error(`Expected --${name} between 0 and ${max}`)
    return n
  }
  const match = /^(\d+)([smh])$/.exec(values.duration)
  const duration = match && Number(match[1]) * { s: 1, m: 60, h: 3600 }[match[2]]
  if (!duration || duration > 7200) throw Error("Expected --duration between 1s and 2h, e.g. 10m")
  return { profile, quiet: values.quiet, seed: number("seed", 2147483647), port: number("port", 65535), duration }
}

function manualHint(url) {
  console.log(`Quiet mode · Start one run: ${url}/#@pipelines/storefront/checks/run`)
  console.log("Use ./scenario.sh resume to restore automatic runs.")
}

async function scenario([action, ...args]) {
  const url = await control("url", [])
  const { token, events } = JSON.parse(await readFile(join(state, "session.json"), "utf8"))
  const { api, cli, launch } = client(state, url, token)
  if (action === "run") {
    const [pipeline, input] = args
    if (!pipeline || !/^[\w-]+\/[\w-]+$/.test(pipeline) || args.length > 2) throw Error(usage)
    await launch(pipeline, input === undefined ? undefined : JSON.parse(input))
    return
  }
  if (action === "approve" || action === "reject") {
    const [target, version = "v1"] = args
    const run = target?.split("#").at(-1)
    if (!run || args.length > 2) throw Error(usage)
    const { status } = await api("/api/signal", {
      run, name: "approval", key: version, data: action, id: "playground-review",
    })
    console.log(`Decision ${status}: ${url}/#${encodeURIComponent(run)}`)
    return
  }
  if (action === "simulate" || action === "history") {
    const live = action === "history"
    const studies = { capacity: live ? "history" : "scale", frequency: "frequency", remove: "remove", outage: "outage" }
    const [study = "capacity"] = args
    if (args.length > 1 || !Object.hasOwn(studies, study)) throw Error(usage)
    const dir = join(import.meta.dirname, "simulations")
    const source = live
      ? ["--server", url, "--project", "media", "--pipeline", "transcode", "--since", "15m"]
      : ["--workload", join(dir, "media.json")]
    try {
      console.log(await cli("simulate", join(dir, studies[study] + ".json"), ...source))
    } catch (error) {
      if (!live || !error.stderr?.includes("no runs in the selected workload")) throw error
      throw Error("No completed transcodes recorded in the last 15 minutes yet. Try ./scenario.sh simulate or wait for the first clip.")
    }
    return
  }
  if (args.length) throw Error(usage)
  switch (action) {
    case "quiet":
      console.log(`Paused ${await setQuiet(state, api, true)} triggers. Existing work can finish.`)
      manualHint(url)
      break
    case "resume":
      console.log(`Resumed ${await setQuiet(state, api, false)} triggers.`)
      break
    case "hotfix":
      await launch("storefront/checks", { revision: "hotfix" }, { priority: "critical" })
      break
    case "broken-ci":
      await launch("storefront/checks", { revision: "pr-discount", failShard: 3 })
      break
    case "alert": {
      const source = (await api("/api/sources")).find(s => s.project === "operations" && s.kind === "external")
      if (!source) throw Error("The operations alert source is missing")
      const event = { id: randomUUID(), type: "replica.lag", data: { seconds: 45 } }
      console.log(await api(`/v1/sources/${encodeURIComponent(source.id)}/events`, event, events))
      break
    }
    case "burst":
      for (let i = 1; i <= 6; i++) await launch("storefront/checks", { revision: `pr-${i}` })
      break
    case "large":
      await launch("analytics/transform", { partitions: 500 }, { jobs: 8 })
      break
    case "retry": case "failure": case "timeout":
      await launch("operations/drill", { mode: action })
      break
    case "deploy": case "rollback":
      await launch("storefront/deploy", { version: "v1", failCanary: action === "rollback" })
      break
    default: throw Error(usage)
  }
}

async function main([command, ...args]) {
  if (args.includes("--help") || !command) return console.log(usage)
  if (command === "scenario") return scenario(args)
  if (command !== "start") return control(command, args)
  const opts = options(args)
  await start(opts, () => prepare(state, opts), async (url, setup) => {
    await populate(state, url, setup)
    console.log(`\nNebula Playground · ${opts.profile} · ${setup.agents.filter(a => a.enabled).length} agents\n${url}/\n`)
    console.log("Initial logins (private to this playground):")
    for (const [user, password] of Object.entries(setup.accounts.passwords)) console.log(`  ${user.padEnd(10)} ${password}`)
    if (opts.quiet) manualHint(url)
    console.log(`\nPress Ctrl+C or run ./stop.sh to stop. Automatic stop after ${opts.duration}s.`)
  })
}

try {
  await main(process.argv.slice(2))
} catch (error) {
  console.error(error.message)
  process.exitCode = 1
}
