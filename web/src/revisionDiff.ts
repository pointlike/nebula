type Sources = Record<string, string>

export function changedFiles(before: Sources, after: Sources) {
  const paths = new Set([...Object.keys(before), ...Object.keys(after)])
  return [...paths].sort().flatMap(path => {
    const a = Object.hasOwn(before, path) ? before[path] : undefined
    const b = Object.hasOwn(after, path) ? after[path] : undefined
    return a === b ? [] : [{ path, before: a, after: b }]
  })
}

// Bound both the split and the rendered diff. Large files use the source viewer.
export function diffLines(before?: string, after?: string) {
  if ((before?.length ?? 0) + (after?.length ?? 0) > 128 * 1024) return
  const limit = 2000
  const a = before?.split("\n", limit + 1) ?? []
  const b = after?.split("\n", limit + 1) ?? []
  if (a.length + b.length > limit) return

  // Keep the common suffix, then align edits on unique lines in the new
  // source. Both cursors only advance, even for highly repetitive input.
  let endA = a.length, endB = b.length
  while (endA && endB && a[endA - 1] === b[endB - 1]) { endA--; endB-- }
  const positions = new Map<string, number>()
  for (let j = 0; j < endB; j++) positions.set(b[j], positions.has(b[j]) ? -1 : j)
  const lines: string[] = []
  let j = 0
  for (let i = 0; i < endA; i++) {
    const match = j < endB && a[i] === b[j] ? j : positions.get(a[i])
    if (match === undefined || match < j) {
      lines.push("- " + a[i])
      continue
    }
    while (j < match) lines.push("+ " + b[j++])
    lines.push("  " + b[j++])
  }
  while (j < endB) lines.push("+ " + b[j++])
  while (j < b.length) lines.push("  " + b[j++])
  return lines
}

// Avoid asking the browser to lay out a multi-megabyte line or millions of
// newlines. Prefer a line boundary and never split a Unicode code point.
export function sourcePages(source: string) {
  const pages: string[] = []
  const size = 32 * 1024
  let start = 0
  while (start + size < source.length) {
    const chunk = source.slice(start, start + size)
    const line = chunk.lastIndexOf("\n") + 1
    const end = line > size / 2 ? line : /[\uD800-\uDBFF\r]$/.test(chunk) ? size - 1 : size
    pages.push(chunk.slice(0, end))
    start += end
  }
  pages.push(source.slice(start))
  return pages
}
