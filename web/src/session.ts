import { createQuery } from "./query"
import { createSignal } from "solid-js"

export type Grant = { subject: string; role: string; scope: string }
export type Me = {
  name: string; admin: boolean; teams: string[]; grants: Grant[]; session: boolean; managed: boolean
}
type Session = { me?: Me; oidc?: boolean }

const [generation, change] = createSignal(0)
export const checkSession = () => change(n => n + 1)

// Only an explicit no-content response denotes the local dashboard.
export function createSession() {
  const session = createQuery(generation, async (): Promise<Session> => {
    const res = await fetch("/api/me", { cache: "no-store" })
    if (res.status === 204) return {}
    if (res.status === 401) return { oidc: !!(await res.json()).oidc }
    if (!res.ok) throw new Error(`HTTP ${res.status}: ${res.statusText}`)
    return { me: await res.json() }
  })
  return session
}
