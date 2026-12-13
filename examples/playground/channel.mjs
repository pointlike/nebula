import { once } from "node:events"
import {
  closeSync, constants, fstatSync, lstatSync, mkdirSync, openSync, readFileSync, rmSync, writeFileSync,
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
// Binding it is also the exclusive lock, held from before prepare until all children exit.
const address = fd => `/proc/self/fd/${fd}/control.sock`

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
  try {
    await once(server, "listening")
  } catch (error) {
    if (error.code === "EADDRINUSE") throw Error("Playground is already running or its control socket is still present")
    throw error
  }
  return server
}

export async function listen(handle) {
  const fd = openState(true)
  try {
    const server = await bind(fd, handle)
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
      if (error.code !== "ENOENT") throw error
      if (!stop) throw Error("Playground is not running")
    })
    if (command === "url") return result
    if (!stop) return console.log(result)
    if (command === "reset") {
      // Reacquire the same directory's lock before deleting anything: another
      // start may have won the race since the supervisor acknowledged stop.
      const lock = await bind(fd, () => { throw Error("Reset in progress") })
      try {
        const current = lstatSync(state), owned = fstatSync(fd)
        if (current.dev !== owned.dev || current.ino !== owned.ino) throw Error("Playground directory changed")
        rmSync(state, { recursive: true })
      } finally {
        lock.close()
      }
    }
    console.log(command === "reset" ? "Playground reset." : "Playground stopped.")
  } finally {
    closeSync(fd)
  }
}
