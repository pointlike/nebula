import type { Agent, Token } from "../AdminAccess"
import type { Resources } from "../model"

export type CredentialFilters = { owner: string; type: string; status: string }
export const noFilters: CredentialFilters = { owner: "", type: "", status: "" }

// The API lists active credentials only. A row can expire between refreshes;
// keep its public ID visible until the next authoritative response.
export function expiry(token: Token, now: number) {
  const remaining = token.expires - now
  if (remaining <= 0) return "expired"
  return remaining <= 24 * 60 * 60 * 1_000_000 ? "soon" : "later"
}

export function credentialCounts(rows: Token[], now: number) {
  let sessions = 0, soon = 0, expired = 0
  for (const token of rows) {
    if (token.session) sessions++
    const status = expiry(token, now)
    if (status === "soon") soon++
    if (status === "expired") expired++
  }
  return { sessions, tokens: rows.length - sessions, soon, expired }
}

export function credentials(rows: Token[], filters: CredentialFilters, now: number, sessionID?: string) {
  const { owner, type, status } = filters
  if (!owner && !type && !status) return rows
  return rows.filter(t => {
    if (owner && t.name !== owner || type && type !== (t.session ? "session" : "token")) return false
    if (status === "current") return t.session && t.id === sessionID
    if (status === "others") return t.session && t.id !== sessionID
    return !status || expiry(t, now) === status
  })
}

export type VisibleAgent = Agent & {
  canUse: boolean; canManage: boolean; capacity?: Resources; used?: Resources
}

export function canToggle(a: VisibleAgent) {
  return a.canManage && a.online && !a.disabled
}

export function agentStatus(a: VisibleAgent) {
  return a.disabled ? "Disabled" : a.online ? "Online" : "Offline"
}

export type AgentAccess = "" | "use" | "manage"

export function scopedAgents(rows: VisibleAgent[], access: AgentAccess, pool: string, status: string) {
  if (!access && !pool && !status) return rows
  return rows.filter(a => {
    if (pool && a.pool !== pool) return false
    if (status === "Draining" ? !a.draining : status && status !== agentStatus(a)) return false
    if (access === "use") return a.canUse
    if (access === "manage") return a.canManage
    return true
  })
}
