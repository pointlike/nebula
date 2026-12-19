import { Grid3x3, KeyRound, ScanSearch } from "@lucide/solid"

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
