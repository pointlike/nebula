import { input, lazy, recoveryPolicy, request, type RecoveryOptions, type Task } from "./sdk.ts"
import { configure, type Scheduling } from "./scheduling.ts"
import { checkEnvironment, type Environment } from "./environment.ts"

export type Artifact = {
  readonly kind: "tree"
  readonly digest: string
  readonly size: number
}

// Keep the original handler name for existing registries and overrides.
export function snapshot(): Task<Artifact> {
  return lazy("step", "snapshot", [], id => request<Artifact>(id, "snapshot", null, 0), "source")
}

type Command = Scheduling & RecoveryOptions & {
  input?: Artifact | Task<Artifact>
  argv: readonly [string, ...string[]]
  env?: Readonly<Record<string, string>>
  environment?: Environment
}

export type Build = Command & {
  outputs: readonly [string, ...string[]]
  // Opt in only when the declared inputs determine the entire output tree.
  cache?: { tools?: readonly string[], version?: string }
}

export function exec(name: string, options: Build): Task<Artifact>
export function exec(name: string, options: Command & { outputs?: never, cache?: never }): Task<void>
export function exec(name: string, { input: tree, resources, requires, concurrency, preemption, recovery, environment, ...command }: Command & { outputs?: readonly string[] }) {
  if (environment !== undefined) checkEnvironment(environment)
  const policy = recoveryPolicy(recovery)
  return lazy<Artifact | void>("step", name, [tree], async (id, values) => {
    const ref = await input(id, values)
    configure(id, { resources, requires, concurrency, preemption }, [], environment)
    return request<Artifact | void>(id, name, { ...command, input: ref }, 1, policy)
  }, "exec")
}
