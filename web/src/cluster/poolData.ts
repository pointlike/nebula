import { accepting } from "./agentState.ts"
import { executing, type Response, type Work, type Worker } from "./types.ts"
import type { State } from "./resourceData"

export type Registration = {
  id: string; pool: string; source: "enrolled" | "config" | "local" | "revoked"; version: number; disabled: boolean
}
export type Member = { id: string; registration?: Registration; agent?: Worker }
export type Group = { members: Member[]; connected: Worker[]; accepting: number }
type Step = Pick<Work, "run" | "queue" | "invocation" | "attempt" | "state" | "step" | "reason">
type Demand = { running: number; waiting: number; examples: Step[] }

// Registrations include agents that have never connected. Fleet records can
// outlive a move, so never count old advertisements toward the new capacity.
export function poolMembers(registrations: Registration[], fleet: Worker[]) {
  const groups = new Map<string, Group>()
  const agents = new Map(fleet.map(a => [a.id, a]))
  function add(name: string, member: Member) {
    let group = groups.get(name)
    if (!group) {
      group = { members: [], connected: [], accepting: 0 }
      groups.set(name, group)
    }
    group.members.push(member)
    const { registration, agent } = member
    if (!registration?.disabled && agent?.connected && agent.pool === name) {
      group.connected.push(agent)
      if (accepting(agent)) group.accepting++
    }
  }
  for (const registration of registrations) {
    const { id, pool } = registration
    if (registration.source !== "revoked") add(pool, { id, registration, agent: agents.get(id) })
    agents.delete(id)
  }
  for (const agent of agents.values()) add(agent.pool, { id: agent.id, agent })
  return groups
}

// Count seats and allocation only for pools visible in the configuration.
// poolMembers has already excluded offline, disabled and stale advertisements.
export function poolCapacity(names: string[], groups: Map<string, Group>) {
  const agents: Worker[] = []
  let total = 0, available = 0
  for (const name of names) {
    const group = groups.get(name)
    if (!group) continue
    total += group.members.length
    available += group.accepting
    for (const agent of group.connected) agents.push(agent)
  }
  return { agents, total, available }
}

// Active leases belong to their actual agent, even without a placement
// requirement. Ready steps that can use any pool must not inflate every row.
// Keep only enough fields for the six example links, never placement maps.
export function poolDemand(data: Response) {
  const pools = new Map(data.agents?.map(a => [a.id, a.pool]))
  const groups = new Map<string, Demand>()
  function add(name: string | undefined, w: Response["active"][number]) {
    if (!name) return
    let group = groups.get(name)
    if (!group) {
      group = { running: 0, waiting: 0, examples: [] }
      groups.set(name, group)
    }
    const key = executing(w) ? "running" : "waiting"
    if (++group[key] <= 3) {
      const { run, queue, invocation, attempt, state, reason } = w
      group.examples.push({ run, queue, invocation, attempt, state, reason, step: w.step || w.handler })
    }
  }
  for (const w of data.waiting ?? []) add(w.options.requires?.pool, w)
  for (const w of data.active ?? []) add((w.agent && pools.get(w.agent)) || w.options.requires?.pool, w)
  return { groups, sampled: data.waiting?.length ?? 0, total: data.total ?? 0 }
}

export type AgentAction = "disable" | "enable" | "move" | "revoke"

export function agentChange(agent: Registration, action: AgentAction, state: State, pool?: string) {
  if (agent.source !== "enrolled") throw new Error("Only enrolled agents can be changed here.")
  const { id, version } = agent
  if (action !== "move") return { id, version, action }
  const pools = state.config.pools
  if (!pool || agent.pool === pool || !pools || !Object.hasOwn(pools, pool) || pools[pool].archived) {
    throw new Error("Choose another active pool.")
  }
  return { id, version, action, pool }
}

export function enrollCommand(origin: string, id: string) {
  const quote = (s: string) => `'${s.replaceAll("'", "'\\''")}'`
  return `nebula agent enroll --server ${quote(origin)} --name ${quote(id)} --token-env NEBULA_ENROLL_TOKEN`
}
