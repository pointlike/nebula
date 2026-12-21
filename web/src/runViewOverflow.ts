// Keep a prefix in the original order, reserving room for the selected
// view wherever it falls. More (including its gap) costs nothing if all fit.
export function overflowStart(widths: number[], selected: number, space: number, more: number, gap: number) {
  const total = widths.reduce((sum, width) => sum + width + gap, -gap)
  if (total <= space) return widths.length
  let used = more + widths[selected]
  for (let i = 0; i < widths.length; i++) {
    if (i === selected) continue
    used += gap + widths[i]
    if (used > space) return i
  }
  return widths.length
}
