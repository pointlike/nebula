import type { Log } from "./model"
import type { LogLine, LogRange } from "../logs/window"

// Color and severity are independent. Treat recognizable diagnostics as hints;
// ordinary stderr, an ANSI foreground or a nonzero exit alone proves nothing
// about the location of the failure.
const diagnostic = /(?:^|\s)(?:fatal error|error(?: [a-z]+\d+)?|panic|fatal|[\w.]*exception|[\w.]*error):|^\s*(?:\[error\]|FAIL(?:ED)?\s|Traceback \(most recent call last\):)/i
type Tone = LogLine["tone"]
const colors: Record<number, Tone> = {
  31: "red", 91: "red", 32: "success", 92: "success", 33: "warning", 93: "warning",
  34: "info", 94: "info", 36: "info", 96: "info",
}

// Use the first colored text as the row accent. Keep the final foreground
// for the next line, including when a reset is split across writes.
function decode(raw: string, color: Tone) {
  let tone: Tone
  const frame = raw.endsWith("\r") ? raw.slice(0, -1) : raw
  let start = frame.lastIndexOf("\r") + 1
  const progress = start > 0
  const clean = frame.includes("\x1b") ? frame.replace(/\x1b(?:\[([0-9;?]*)([A-Za-z]|$)|$)/g,
    (sequence: string, codes: string, command: string, offset: number) => {
      // Discarded progress frames can change the foreground, but only
      // characters in the visible frame determine the accent.
      if (offset > start) tone ??= color
      start = Math.max(start, offset + sequence.length)
      if (command === "m") {
        for (const code of codes.split(";").map(Number)) {
          if (code === 0 || code === 39) color = undefined
          else if (code >= 30 && code <= 37 || code >= 90 && code <= 97) color = colors[code]
        }
      }
      return ""
    }) : frame
  const text = progress ? clean.slice(clean.lastIndexOf("\r") + 1) : clean
  return { color, text, tone: diagnostic.test(text) ? "error" as const : tone ?? color, progress }
}

// The journal stores writes, not lines. Reserve a number at the first byte
// so interleaved streams, retries and later progress frames never renumber a
// link. Only the unfinished line of each stream can change on an append.
export function logBuffer() {
  const lines: LogLine[] = []
  const numbers = new Map<number, number>()
  type PartialLine = { index: number; raw: string }
  const partial = new Map<string, PartialLine>()
  const foreground = new Map<string, Tone>()
  function render(key: string, pending: PartialLine, complete: boolean) {
    const { color, ...line } = decode(pending.raw, foreground.get(key))
    lines[pending.index] = { ...lines[pending.index], ...line }
    if (complete) {
      if (color) foreground.set(key, color)
      else foreground.delete(key)
    }
  }
  return (writes: Log[]) => {
    const changed = new Set<string>()
    for (const write of writes) {
      const { id, stream, at, text } = write
      const attempt = write.attempt || 1
      const key = `${id}:${attempt}:${stream}`
      let pending = partial.get(key)
      for (let start = 0; start < text.length;) {
        const end = text.indexOf("\n", start)
        const part = text.slice(start, end < 0 ? text.length : end)
        if (!pending) {
          const number = (numbers.get(id) ?? 0) + 1
          numbers.set(id, number)
          pending = { index: lines.length, raw: "" }
          lines.push({ id, number, attempt, stream, at, text: "" })
        }
        pending.raw += part
        if (end < 0) break
        render(key, pending, true)
        pending = undefined
        start = end + 1
      }
      if (pending) {
        partial.set(key, pending)
        changed.add(key)
      } else {
        partial.delete(key)
        changed.delete(key)
      }
    }
    // Only decode a growing fragment once per response, even if it arrived
    // in thousands of tiny writes.
    for (const key of changed) render(key, partial.get(key)!, false)
    return lines.slice()
  }
}

export function runRoute(hash: string) {
  const query = new URLSearchParams(hash.split("?")[1])
  const id = Number(query.get("invocation"))
  const invocation = Number.isSafeInteger(id) && id > 0 ? id : undefined
  const view = query.get("view")
  if (view !== "logs" && !(view === "inspect" && invocation)) return { invocation }
  const match = /^([1-9]\d*)(?:-([1-9]\d*))?$/.exec(query.get("lines") ?? "")
  const from = Number(match?.[1]), to = Number(match?.[2] ?? from)
  const range = invocation && Number.isSafeInteger(from) && Number.isSafeInteger(to)
    ? { id: invocation, from, to } : undefined
  return { invocation, view, range, scope: view === "logs" && query.has("all") ? undefined : invocation }
}

export function logHref(id: string, scope?: number, range?: LogRange, inspector = false, selected?: number) {
  const query = new URLSearchParams()
  const step = scope ?? range?.id ?? selected
  if (step) query.set("invocation", String(step))
  query.set("view", inspector ? "inspect" : "logs")
  if (!scope && step) query.set("all", "1")
  if (range) {
    query.set("lines", range.from === range.to ? String(range.from) : `${range.from}-${range.to}`)
  }
  return `#${encodeURIComponent(id)}?${query}`
}
