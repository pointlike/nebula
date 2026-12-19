import { hooks } from "../../sdk/runtime.ts"
import type { Artifact, Build } from "./build.ts"
import { input, lazy, request, schedule, type Demand, type Task } from "./sdk.ts"
import { configure, type Scheduling } from "./scheduling.ts"
import { checkEnvironment, type Environment } from "./environment.ts"

type Placement = Omit<Scheduling, "preemption"> & { recovery?: never, retry?: never, secretFiles?: never, resourceFiles?: never }
export type WorkspaceOptions = Placement & { environment?: Environment }
type CommandOptions = Placement & { environment?: never }

function checkPlacement(options?: Placement) {
  if (options?.retry !== undefined) throw new TypeError("retry is unavailable in a mutable workspace")
  if (options?.recovery !== undefined) throw new TypeError("recovery is unavailable in a mutable workspace")
  if (options && (options.secretFiles !== undefined || options.resourceFiles !== undefined || "bindings" in options)) {
    throw new TypeError("secretFiles and resourceFiles are unavailable in a mutable workspace")
  }
}

function checkOverride(options: CommandOptions) {
  checkPlacement(options)
  if (options.environment !== undefined) throw new TypeError("Set the environment on the workspace, not individual operations")
}

export type Workspace = {
  exec(name: string, argv: Build["argv"], options?: CommandOptions): Task<void>
  snapshot(paths: Build["outputs"]): Task<Artifact>
}

export type WorkspaceExec = { input: Artifact, argv: Build["argv"] }
export type WorkspaceSnapshot = { input: Artifact, paths: Build["outputs"] }

function escaped(): never {
  throw new Error("Workspace handles cannot escape their scope")
}

// The parent invocation identifies the scope. Only immutable inputs and
// operation arguments cross the wire; the host owns the working directory.
export function workspace<T>(
  tree: Artifact | Task<Artifact>, body: (ws: Workspace) => T | PromiseLike<T>,
  options?: WorkspaceOptions,
): Task<T> {
  checkPlacement(options)
  // Capture once, even if the caller mutates the options object later.
  const environment = options?.environment
  if (environment !== undefined) checkEnvironment(environment)
  return lazy<T>("pipeline", "workspace", [tree], async (id, values) => {
    const ref = await input(id, values) as Artifact
    const owner = hooks.__nebulaScope!
    owner({ parent: id })
    let closed = false
    let busy = false
    let conflict: Error | undefined

    function check(parent?: number) {
      if (closed || hooks.__nebulaScope !== owner || (parent ?? owner().parent) !== id) escaped()
    }

    function operation<O>(name: string, handler: string, args: WorkspaceExec | WorkspaceSnapshot, placement = options): Task<O> {
      check()
      checkPlacement(placement)
      const task = lazy<O>("step", name, [], async step => {
        if (closed || busy) {
          hooks.__nebulaSettle(step, "failed")
          if (closed) escaped()
          conflict = new Error("Overlapping workspace operations: await each operation before starting the next")
          throw conflict
        }
        busy = true
        try {
          // Reject simultaneous demands (e.g. all([writeA, writeB]))
          // before either command reaches the host.
          await Promise.resolve()
          if (conflict) {
            hooks.__nebulaSettle(step, "failed")
            throw conflict
          }
          if (placement) configure(step, placement, [], environment)
          return await request<O>(step, name, args, 1)
        } finally {
          busy = false
          conflict = undefined
        }
      }, handler)
      // Check both native await and direct task dependencies, including a
      // second observation of an already memoized task outside its owner.
      const scoped = {
        [schedule](demand: Demand) {
          // A join schedules dependencies in a later thenable job. Its
          // captured parent, not the current job, is the consumer.
          check(demand.parent)
          return task[schedule](demand)
        },
        get then() {
          check()
          return task.then
        },
        toJSON: escaped,
      }
      return scoped
    }

    const ws = {
      exec(name: string, argv: Build["argv"], override?: CommandOptions) {
        if (override) checkOverride(override)
        return operation<void>(name, "workspace.exec", { input: ref, argv }, override ? {
          ...options, ...override,
          resources: { ...options?.resources, ...override.resources },
          requires: { ...options?.requires, ...override.requires },
        } : options)
      },
      snapshot(paths: Build["outputs"], override?: CommandOptions) {
        if (override) checkOverride(override)
        return operation<Artifact>("snapshot", "workspace.snapshot", { input: ref, paths })
      },
      toJSON: escaped,
    }
    try {
      const result = await body(ws)
      if (result === ws) escaped()
      // Allow the lazy resolver to start any pending thenable demand.
      await Promise.resolve()
      if (busy) throw new Error("Workspace returned with unjoined work")
      hooks.__nebulaSettle(id, "passed")
      return result
    } catch (error) {
      hooks.__nebulaSettle(id, "failed")
      throw error
    } finally {
      closed = true
    }
  }, "workspace")
}
