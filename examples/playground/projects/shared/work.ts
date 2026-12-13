import { exec } from "@nebula/sdk/build"
import { profile } from "./profile.ts"

export { profile }

// Arrivals and service times are independent knobs. The quick fleet combines
// two pairs of pools so all projects still run with only three remote workers.
export function cadence(seconds: number): `${number}s` {
  return `${Math.max(1, Math.round(seconds / profile.rate))}s`
}

export function seconds(value: number) {
  return String(Math.round(value * 1000 / profile.speed) / 1000)
}

export function pool(name: string) {
  if (profile.name === "quick" && name === "test") return "build"
  if (profile.name === "quick" && name === "analytics") return "general"
  return name
}

// A real command holds a worker slot without burning a core. A durable SDK
// sleep would suspend the run and release the slot, hiding the bottleneck.
export function work(name: string, worker: string, duration: number, message = name) {
  return exec(name, {
    requires: { pool: pool(worker) },
    argv: ["sh", "-ec", 'echo "$1"; sleep "$2"', name, message, seconds(duration)],
  })
}

export function produce(name: string, worker: string, duration: number, path: string, content: string) {
  return exec(name, {
    requires: { pool: pool(worker) },
    argv: ["sh", "-ec", `
      echo "Preparing $1"
      sleep "$2"
      mkdir -p "$(dirname "$1")"
      printf '%s\\n' "$3" > "$1"
    `, name, path, seconds(duration), content],
    outputs: [path],
    recovery: "repeat", // Only rewrites a file in a fresh command directory.
  })
}
