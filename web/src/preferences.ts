export function preference(key: string) {
  try { return localStorage.getItem(key) } catch { return null }
}

export function remember(key: string, value: string) {
  try { localStorage.setItem(key, value) } catch { /* Storage may be disabled. */ }
}

export function applyAppearance() {
  document.documentElement.dataset.theme = preference("theme") === "dark" ? "dark" : "light"
  document.documentElement.dataset.density = preference("density") === "compact" ? "compact" : "comfortable"
}
