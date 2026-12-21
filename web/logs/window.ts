export type LogLine = {
  id: number
  number: number
  at: number
  attempt: number
  stream: string
  text: string
  tone?: "success" | "error" | "warning" | "info" | "red"
  progress?: boolean
}
export type LogRange = { id: number; from: number; to: number }

export const lineHeight = 21
export const foldWidth = 6 // monospace columns
export const key = (line: LogLine) => `${line.id}:${line.number}`
export const includes = (range: LogRange | undefined, line: LogLine) =>
  range?.id === line.id && line.number >= Math.min(range.from, range.to) && line.number <= Math.max(range.from, range.to)

type Row = { line: LogLine; index: number; count: number; open: boolean; locked: boolean; matches: number[]; first: number }
type Hit = { row: number; column: number }

// A single minified line can have hundreds of thousands of hits. Bound the
// number of mark elements while keeping the whole text and search index.
export function highlights(row: Row, hit: number) {
  const limit = 512
  if (row.matches.length <= limit) return row.matches
  const start = Math.max(0, Math.min(row.matches.length - limit, hit - row.first - limit / 2))
  return row.matches.slice(start, start + limit)
}

export function anchorRow(rows: Row[], saved: LogLine) {
  return rows.findIndex(({ line, count, open }) => line.id === saved.id &&
    (line.number === saved.number || !open && line.number < saved.number && line.number + count > saved.number))
}

// Keep the originals for exports. A match or a permalink into a folded group
// exposes every original number, even if the group has never been opened.
export function indexOutput(lines: LogLine[], query: string, expanded: Set<string>, range?: LogRange) {
  const rows: Row[] = [], hits: Hit[] = []
  const needle = query.toLowerCase()
  let longest = 0, cause = -1
  for (let i = 0; i < lines.length;) {
    const line = lines[i]
    if (cause < 0 && line.tone === "error") cause = rows.length
    let end = i + 1
    while (end < lines.length) {
      const next = lines[end]
      if (next.id !== line.id || next.number !== line.number + end - i || next.attempt !== line.attempt ||
        next.text !== line.text || next.stream !== line.stream || next.tone !== line.tone) break
      end++
    }
    const matches: number[] = []
    if (needle) {
      const text = line.text.toLowerCase()
      for (let pos = text.indexOf(needle); pos >= 0; pos = text.indexOf(needle, pos + needle.length)) matches.push(pos)
    }
    const count = end - i
    const linked = range?.id === line.id && Math.min(range.from, range.to) < line.number + count && Math.max(range.from, range.to) >= line.number
    const locked = matches.length > 0 || linked
    const open = count > 1 && (locked || expanded.has(key(line)))
    longest = Math.max(longest, line.text.length + (count > 1 ? foldWidth : 0))
    for (let j = i; j < (open ? end : i + 1); j++) {
      const row = rows.length
      rows.push({ line: lines[j], index: row, count: j === i ? count : 1, open, locked, matches, first: hits.length })
      for (const column of matches) hits.push({ row, column })
    }
    i = end
  }
  return { rows, hits, longest, cause }
}

// A single prefix sum per resize/filter, then two binary searches per scroll.
// The CSS uses the same measured monospace column width and breaks anywhere.
export function offsets(rows: Row[], columns: number) {
  const y = [0]
  for (const { line, count } of rows) {
    const width = Math.max(1, columns - (count > 1 ? foldWidth : 0))
    y.push(y[y.length - 1] + lineHeight * Math.max(1, Math.ceil(line.text.length / width)))
  }
  return y
}

export function rowAt(y: number[], top: number) {
  let low = 0, high = y.length - 1
  while (low + 1 < high) {
    const mid = (low + high) >>> 1
    if (y[mid] <= top) low = mid
    else high = mid
  }
  return low
}
