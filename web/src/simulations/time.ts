const units: Record<string, number> = { h: 36e8, m: 60e6, s: 1e6, ms: 1e3, us: 1, µs: 1, μs: 1, ns: .001 }

// For positioning editor marks. The Go engine validates the wire values.
export function parseUs(value: string) {
  const text = value.trim().replace(/^\+/, "")
  if (text === "0") return 0
  const part = /(\d+(?:\.\d*)?|\.\d+)(h|m(?!s)|s|ms|[uµμ]s|ns)/gy
  let sum = 0
  while (part.lastIndex < text.length) {
    const match = part.exec(text)
    if (!match) return NaN
    sum += Number(match[1]) * units[match[2]]
  }
  return text && Number.isSafeInteger(Math.round(sum)) ? Math.round(sum) : NaN
}

export function clock(us: number) {
  const s = Math.floor(us / 1e6)
  const pad = (n: number) => String(n).padStart(2, "0")
  return (s >= 3600 ? `${Math.floor(s / 3600)}:` : "") + `${pad(Math.floor(s / 60) % 60)}:${pad(s % 60)}`
}
