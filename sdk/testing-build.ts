import { exec, snapshot, workspace, type Artifact } from "./build.ts"
import { mock, type Fixture, type StepOverride } from "./testing-mocks.ts"
import { MissingFixture } from "./testing-fixtures.ts"

/** An inert tree reference for tests. No filesystem or artifact store is involved. */
export function artifact(digest: string, size = 0): Artifact {
  if (!digest.trim() || !Number.isSafeInteger(size) || size < 0) throw new TypeError("Expected an artifact digest and non-negative size")
  return { kind: "tree", digest, size }
}

type Commands<T> = {
  /** Fixtures by command name. Use undefined for a successful command with no output. */
  exec?: Readonly<Record<string, Fixture<T>>>
  /** Explicit fallback for commands not listed in exec. Omit to reject unknown names. */
  defaultExec?: Fixture<T>
}

function commands<T>(options: Commands<T>, make: (fixture: Fixture<T> | undefined) => StepOverride) {
  const entries: StepOverride[] = Object.entries(options.exec ?? {}).map(([name, fixture]) => ({
    ...make(fixture), name,
  }))
  if (Object.hasOwn(options, "defaultExec")) entries.push(make(options.defaultExec))
  return entries
}

/** Mock snapshot(path) and selected exec() commands. Only commands declaring outputs return a tree. */
export function mockBuild(options: Commands<typeof exec> & { snapshot?: Fixture<typeof snapshot> }): StepOverride[] {
  const entries = commands<typeof exec>(options, fixture => mock(exec, async (command, info) => {
    if (fixture instanceof Error) throw fixture
    const result = typeof fixture === "function" ? await fixture(command, info) : fixture
    if (!command.outputs) return
    if (!result) throw new MissingFixture(`Missing output artifact for exec "${info.name}"`)
    return result
  }))
  if (options.snapshot !== undefined) entries.push(mock(snapshot, options.snapshot))
  return entries
}

/** Mock ws.exec() and ws.snapshot() independently of the immutable build operations. */
export function mockWorkspace(options: Commands<typeof workspace.exec> & {
  snapshot?: Fixture<typeof workspace.snapshot>
}): StepOverride[] {
  const entries = commands<typeof workspace.exec>(options, fixture => mock(workspace.exec, fixture))
  if (options.snapshot !== undefined) entries.push(mock(workspace.snapshot, options.snapshot))
  return entries
}
