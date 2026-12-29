import { input, lazy, recoveryPolicy, request, type RecoveryOptions, type Task } from "./sdk.ts"
import { configure, type Scheduling } from "./scheduling.ts"
import { retryPolicy, type RetryOptions } from "./durable.ts"
import { checkEnvironment, type Environment } from "./environment.ts"
import { fileRequests, type FileBindings } from "./bindings.ts"

export { workspace } from "./workspace.ts"

export type Artifact = {
  readonly kind: "tree"
  readonly digest: string
  readonly size: number
}

export function snapshot(path: string): Task<Artifact> {
  if (arguments.length !== 1 || typeof path !== "string") {
    throw new TypeError('snapshot(path) requires one directory path as a string; use "." for the --allow-read root')
  }
  if (/[\\:\0\ud800-\udfff]/u.test(path) ||
      (path !== "." && path.split("/").some(part => !part || part === "." || part === ".."))) {
    throw new TypeError('Invalid snapshot path: use a clean relative directory path such as "src/lib" or "." for the --allow-read root')
  }
  return lazy("step", "snapshot", [], id => request<Artifact>(id, "snapshot", path, 1))
}

type Command = Scheduling & RecoveryOptions & RetryOptions & FileBindings & {
  input?: Artifact | Task<Artifact>
  argv: readonly [string, ...string[]]
  env?: Readonly<Record<string, string>>
  /** On Unix hosts without file bindings, write "completed total [unit]\n"
   * to the descriptor in NEBULA_PROGRESS_FD. Counts and unit are public.
   * Check for the variable first: the channel is best effort. */
  progress?: boolean
  environment?: Environment
}

export type Build = Command & {
  outputs: readonly [string, ...string[]]
  // Opt in only when the declared inputs determine the entire output tree.
  cache?: { tools?: readonly string[], version?: string }
}

export function exec(name: string, options: Build): Task<Artifact>
export function exec(name: string, options: Command & { outputs?: never, cache?: never }): Task<void>
export function exec(name: string, options: Command & { outputs?: readonly string[] }) {
  const {
    input: tree, resources, requires, concurrency, preemption, timeout, queueTimeout,
    recovery, retry, environment, secretFiles, resourceFiles, ...command
  } = options
  if (environment !== undefined) checkEnvironment(environment)
  const bindings = fileRequests(options, command.env)
  if (bindings && command.env) command.env = { ...command.env }
  const policy = recoveryPolicy(recovery)
  const configureRetry = retryPolicy(retry)
  return lazy<Artifact | void>("step", name, [tree], async (id, values) => {
    const ref = await input(id, values)
    configure(id, { resources, requires, concurrency, preemption, timeout, queueTimeout }, [], environment, bindings)
    configureRetry?.(id)
    return request<Artifact | void>(id, name, { ...command, input: ref }, 1, policy)
  }, "exec")
}
