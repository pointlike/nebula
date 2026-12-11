type ScheduleSpec = { kind: string, cron?: string, every?: string, timezone?: string }
type PreviewOptions = { from: string | Date, count?: number }

const minute = 60_000
const day = 24 * 60 * minute
const maxTime = 8.64e15

/** Preview slots strictly after `from`, using it as the anchor for intervals.
 * Cron follows the named zone's wall clock: gaps skip, folds fire twice. */
export function previewSchedule(
  { spec }: { spec: ScheduleSpec }, { from, count = 10 }: PreviewOptions,
): Date[] {
  let at = from instanceof Date ? from.getTime() : Date.parse(from)
  if (!Number.isFinite(at) || typeof from === "string" && !/(?:Z|[+-]\d\d:?\d\d)$/i.test(from)) {
    throw new RangeError("Expected a valid Date or timestamp with a timezone")
  }
  if (!Number.isInteger(count) || count < 0 || count > 100_000) {
    throw new RangeError("Expected count from 0 to 100000")
  }
  const next = compile(spec)
  const dates: Date[] = []
  for (let i = 0; i < count; i++) {
    at = next(at)
    if (!Number.isFinite(at) || at > maxTime) throw new RangeError("Schedule exceeds the Date range")
    dates.push(new Date(at))
  }
  return dates
}

function compile({ kind, cron, every, timezone }: ScheduleSpec) {
  const zone = timezone && timezone !== "UTC" ? offsets(timezone) : undefined
  if (kind === "interval" && every && !cron) {
    const match = /^(\d+(?:\.\d+)?)(ms|s|m|h|d)$/.exec(every)
    const units: Record<string, number> = { ms: 1, s: 1000, m: minute, h: 60 * minute, d: day }
    if (match) {
      const n = Number(match[1]), unit = units[match[2]], ms = Math.round(n * unit)
      if (ms >= 1000 && ms <= 36500 * day && ms / unit === n) return (after: number) => after + ms
    }
    throw new RangeError("Expected an interval in whole milliseconds from 1s to 36500d")
  }
  if (kind !== "cron" || !cron || every) throw new TypeError("Expected a cron or interval trigger")
  const wall = calendar(cron)
  if (!zone) return (after: number) => wall(after + 1)

  // Intl has no ZoneBounds. Cache a short constant-offset span across slots
  // and bisect only spans containing a transition. Never convert an ambiguous
  // wall time directly to an instant; visit both spans of a fold in order.
  const span = 2 * day
  let end = -Infinity, offset = 0
  return (after: number) => {
    let at = after + 1
    for (;;) {
      if (at >= end) {
        offset = zone(at)
        end = Math.min(at + span, maxTime)
        if (zone(end) !== offset) {
          let lo = at
          while (end - lo > 1) {
            const mid = lo + Math.floor((end - lo) / 2)
            if (zone(mid) === offset) lo = mid
            else end = mid
          }
        }
      }
      const candidate = wall(at + offset) - offset
      if (candidate < end || end === maxTime) return candidate
      // Once past any possible fold, skip empty months too. A change of
      // IANA offset cannot move a candidate by more than two days.
      at = end - at === span ? Math.max(end, candidate - span) : end
    }
  }
}

function offsets(timeZone: string) {
  if (/^[+-]/.test(timeZone)) throw new RangeError("Expected an IANA timezone")
  const fmt = new Intl.DateTimeFormat("en-US", { timeZone, timeZoneName: "longOffset" })
  return (at: number) => {
    const name = fmt.formatToParts(at).find(p => p.type === "timeZoneName")!.value
    if (name === "GMT") return 0
    const [h, m, s = 0] = name.slice(4).split(":").map(Number)
    return (name[3] === "-" ? -1 : 1) * ((h * 60 + m) * minute + s * 1000)
  }
}

// Same five-field grammar and day rules as internal/schedule. All calendar
// arithmetic uses UTC accessors, independent of the Node process's timezone.
function calendar(cron: string) {
  const fields = cron.trim().split(/\s+/)
  if (fields.length !== 5) throw new RangeError("Expected five cron fields")
  const minutes = field(fields[0], 0, 59)
  const hours = field(fields[1], 0, 23)
  const days = field(fields[2], 1, 31)
  const months = field(fields[3], 1, 12, ["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"])
  const weekdays = field(fields[4], 0, 7, ["SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"])
  if (weekdays.has(7)) weekdays.add(0)
  const restricted = (s: string) => s !== "*" && s !== "*/1"
  const either = restricted(fields[2]) && restricted(fields[4])
  const lengths = [0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
  if (!either && ![...months].some(m => lengths[m] >= Math.min(...days))) {
    throw new RangeError("Cron has no possible calendar date")
  }

  return (at: number) => {
    const t = new Date(Math.ceil(at / minute) * minute)
    while (Number.isFinite(t.getTime())) {
      if (!months.has(t.getUTCMonth() + 1)) {
        t.setUTCMonth(t.getUTCMonth() + 1, 1)
        t.setUTCHours(0, 0)
        continue
      }
      const dom = days.has(t.getUTCDate()), dow = weekdays.has(t.getUTCDay())
      if (either ? dom || dow : dom && dow) {
        for (let h = t.getUTCHours(); h < 24; h++) {
          if (!hours.has(h)) continue
          for (let m = h === t.getUTCHours() ? t.getUTCMinutes() : 0; m < 60; m++) {
            if (minutes.has(m)) return t.setUTCHours(h, m)
          }
        }
      }
      t.setUTCHours(24, 0)
    }
    throw new RangeError("Schedule exceeds the Date range")
  }
}

function field(text: string, min: number, max: number, names: string[] = []) {
  const values = new Set<number>()
  function value(token: string) {
    if (/^\d+$/.test(token)) return Number(token)
    return names.indexOf(token.toUpperCase()) + min
  }
  for (const part of text.split(",")) {
    const match = /^(\*|(\w+)(?:-(\w+))?)(?:\/(\d+))?$/.exec(part)
    if (!match) throw new RangeError(`Invalid cron field: ${text}`)
    const first = match[2] ? value(match[2]) : min
    const last = match[3] ? value(match[3]) : match[1] === "*" || match[4] ? max : first
    const step = Number(match[4] ?? 1)
    if (first < min || last > max || last < first || step < 1 || step > 2147483647) {
      throw new RangeError(`Invalid cron field: ${text}`)
    }
    for (let n = first; n <= last; n += step) values.add(n)
  }
  return values
}
