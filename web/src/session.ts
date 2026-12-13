import { createQuery } from "./query"
import { createSignal } from "solid-js"

export type Grant = { subject: string; role: string; scope: string }
export type Me = {
  name: string; admin: boolean; teams: string[]; grants: Grant[]; session: boolean; managed: boolean
  hasPassword: boolean; sessionID?: string; expires?: number; oidc: boolean; tokenAuth: boolean
}
type Session = { me?: Me; oidc?: boolean; setup?: boolean }

const [generation, change] = createSignal(0)
export const checkSession = () => change(n => n + 1)

export async function signOut() {
  const res = await fetch("/auth/logout", { method: "POST", headers: { "X-Nebula-Action": "schedule" } })
  if (!res.ok && res.status !== 401) throw new Error("Could not sign out. Try again.")
  history.replaceState(null, "", "/")
  checkSession()
}

// Only an explicit no-content response denotes the local dashboard.
export function createSession() {
  const session = createQuery(generation, async (): Promise<Session> => {
    const res = await fetch("/api/me", { cache: "no-store" })
    if (res.status === 204) return {}
    if (res.status === 401) {
      const { oidc, setup } = await res.json()
      return { oidc: !!oidc, setup: !!setup }
    }
    if (!res.ok) throw new Error(`HTTP ${res.status}: ${res.statusText}`)
    return { me: await res.json() }
  })
  return session
}
