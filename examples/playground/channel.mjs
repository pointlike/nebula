import { once } from "node:events"
import {
  closeSync, constants, fstatSync, lstatSync, mkdirSync, openSync, readdirSync, readFileSync,
  readlinkSync, rmSync, unlinkSync, writeFileSync,
} from "node:fs"
import { createConnection, createServer } from "node:net"
import { join } from "node:path"

export const state = join(import.meta.dirname, ".state")
const marker = join(state, ".playground")
const signature = "Nebula Playground v1\n"

function openState(create) {
  if (create && !lstatSync(state, { throwIfNoEntry: false })) {
    mkdirSync(state, { mode: 0o700 })
    writeFileSync(marker, signature, { flag: "wx", mode: 0o600 })
  }
  const fd = openSync(state, constants.O_DIRECTORY | constants.O_NOFOLLOW)
  try {
    const info = fstatSync(fd)
    if (info.uid !== process.getuid() || (info.mode & 0o077) ||
        !lstatSync(marker, { throwIfNoEntry: false })?.isFile() || readFileSync(marker, "utf8") !== signature) {
      throw Error(`Refusing to use ${state}: expected a private, playground-owned directory`)
    }
    return fd
  } catch (error) {
    closeSync(fd)
    throw error
  }
}

// Keep the Unix socket private and below Linux's path limit even in a deep checkout.
const address = fd => `/proc/self/fd/${fd}/control.sock`

// SIGKILL or a reboot can leave the socket file behind. A refused connection
// alone doesn't prove the detached coordinator and workers stopped too.
async function checkStopped(fd) {
  const path = address(fd)
  const socket = lstatSync(path, { throwIfNoEntry: false })
  if (!socket) return
  try {
    const url = await request(fd, "url", [])
    throw Error(`Playground is already running at ${url}. Run ./stop.sh before restarting.`)
  } catch (error) {
    if (error.code === "ENOENT") return
    if (error.code !== "ECONNREFUSED") throw error
  }
  const bin = join(state, "nebula")
  const live = readdirSync("/proc").filter(pid => {
    if (!/^\d+$/.test(pid)) return false
    try {
      const exe = readlinkSync(`/proc/${pid}/exe`)
      return exe === bin || exe === bin + " (deleted)"
    } catch (error) {
      if (["ENOENT", "ESRCH", "EACCES", "EPERM"].includes(error.code)) return false
      throw error
    }
  })
  if (live.length) throw Error(`Playground supervisor is gone. Stop the remaining ${bin} processes (PIDs ${live.join(", ")}) before retrying.`)
  const current = lstatSync(path)
  if (current.dev !== socket.dev || current.ino !== socket.ino) throw Error("Playground control socket changed")
  unlinkSync(path)
}

// Serialize stale-socket removal with starts and resets. This Linux abstract
// socket carries no commands and vanishes automatically on process exit.
async function exclusive(fd, action) {
  const owned = fstatSync(fd)
  const guard = createServer(socket => socket.destroy())
  guard.listen(`\0nebula-playground-${owned.dev}-${owned.ino}`)
  try {
    await once(guard, "listening")
    const current = lstatSync(state)
    if (current.dev !== owned.dev || current.ino !== owned.ino) throw Error("Playground directory changed")
    await checkStopped(fd)
    return await action()
  } catch (error) {
    if (error.code === "EADDRINUSE") throw Error("Another playground start or reset is in progress")
    throw error
  } finally {
    guard.close()
  }
}

async function bind(fd, handle) {
  const server = createServer({ allowHalfOpen: true }, socket => {
    socket.on("error", () => socket.destroy())
    socket.setTimeout(5000, () => socket.destroy())
    let request = ""
    socket.setEncoding("utf8").on("data", chunk => {
      request += chunk
      if (request.length > 4096) socket.destroy()
    })
    socket.on("end", async () => {
      socket.setTimeout(0)
      try {
        const value = await handle(...JSON.parse(request))
        socket.end(JSON.stringify({ value }))
      } catch (error) {
        socket.end(JSON.stringify({ error: error.message }))
      }
    })
  })
  server.listen(address(fd))
  await once(server, "listening")
  return server
}

export async function listen(handle) {
  const fd = openState(true)
  try {
    const server = await exclusive(fd, () => bind(fd, handle))
    return () => {
      server.close()
      closeSync(fd)
    }
  } catch (error) {
    closeSync(fd)
    throw error
  }
}

async function request(fd, command, args) {
  const info = lstatSync(address(fd))
  if (!info.isSocket() || info.uid !== process.getuid()) throw Error("Invalid playground control socket")
  const socket = createConnection(address(fd))
  socket.setTimeout(60000, () => socket.destroy(Error("Playground control timed out")))
  socket.end(JSON.stringify([command, args]))
  let reply = ""
  for await (const chunk of socket.setEncoding("utf8")) reply += chunk
  const { value, error } = JSON.parse(reply)
  if (error) throw Error(error)
  return value
}

export async function control(command, args) {
  if (["stop", "reset", "url"].includes(command) && args.length) throw Error(`${command} takes no arguments`)
  const stop = command === "stop" || command === "reset"
  if (!lstatSync(state, { throwIfNoEntry: false })) {
    if (stop) return console.log("Playground is already stopped.")
    throw Error("Playground is not running")
  }
  const fd = openState(false)
  try {
    const result = await request(fd, stop ? "stop" : command, args).catch(error => {
      if (error.code !== "ENOENT" && error.code !== "ECONNREFUSED") throw error
      if (!stop) throw Error("Playground is not running")
      if (command === "stop" && error.code === "ECONNREFUSED") return exclusive(fd, () => {})
    })
    if (command === "url") return result
    if (!stop) return console.log(result)
    if (command === "reset") {
      // Another start might have won the race since stop was acknowledged.
      await exclusive(fd, () => rmSync(state, { recursive: true }))
    }
    console.log(command === "reset" ? "Playground reset." : "Playground stopped.")
  } finally {
    closeSync(fd)
  }
}
