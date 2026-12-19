import { Folder, Grid3x3, HardDrive, KeyRound, ScanSearch, SlidersHorizontal, Zap } from "@lucide/solid"

// The palette and permission tabs share the same views. Keep links available
// to pipeline pages without loading the editor or its role reference.
export const permissionViews = [
  { id: "explorer", name: "Access explorer", icon: ScanSearch },
  { id: "matrix", name: "Permission matrix", icon: Grid3x3 },
  { id: "grants", name: "Grants", icon: KeyRound },
] as const

export type PermissionView = typeof permissionViews[number]["id"] | "boundaries"

export function permissionsHref(view: PermissionView, subject = "", scope = "", role = "") {
  const params = new URLSearchParams()
  if (view !== "boundaries") params.set("view", view)
  if (subject) params.set("subject", subject)
  if (scope) params.set("scope", scope)
  if (role) params.set("role", role)
  return `#@access/${view === "boundaries" ? "boundaries" : "grants"}${params.size ? `?${params}` : ""}`
}

export const boundaryHref = (scope: string) => permissionsHref("boundaries", "", scope)

export const settingsViews = [
  { id: "execution", name: "Execution & scheduling", icon: SlidersHorizontal },
  { id: "projects", name: "Project policies", icon: Folder },
  { id: "retention", name: "Retention", icon: HardDrive },
  { id: "automation", name: "Audit & automation", icon: Zap },
] as const

export type SettingsView = typeof settingsViews[number]["id"]

export function settingsHref(view: SettingsView, project?: string) {
  const query = new URLSearchParams({ view })
  if (project) query.set("project", project)
  return `#@access/settings?${query}`
}
