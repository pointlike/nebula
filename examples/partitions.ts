import { child, input, map, pipeline } from "@nebula/sdk"

export const subtotal = pipeline("subtotal", (start: number, rows: number[]) => ({
  start, end: start + rows.length, total: rows.reduce((sum, amount) => sum + amount, 0),
}))

export default pipeline("partitions", async ({ cents, partitions, concurrency }) => {
  if (!Number.isInteger(partitions) || !Number.isInteger(concurrency)) throw Error("Expected whole counts")
  if (cents.length > 16384) throw Error("Batch too large")
  const rows = cents.split(",").map(value => {
    if (!/^\d{1,9}$/.test(value)) throw Error("Expected comma-separated amounts in cents")
    return Number(value)
  })

  const count = Math.min(rows.length, partitions)
  const indexes = Array.from({ length: count }, (_, i) => i)
  const parts = await map(indexes, { concurrency }, i => {
    const start = Math.floor(i * rows.length / count)
    const end = Math.floor((i + 1) * rows.length / count)
    return child(subtotal, start, rows.slice(start, end))
  })

  // map returns input order even if later partitions finish first.
  const total = parts.reduce((sum, part) => sum + part.total, 0)
  return { parts, total }
}, {
  inputs: {
    cents: input.string({ default: "350,125,99,1500,250,150,300" }),
    partitions: input.number({ default: 3, min: 1, max: 64 }),
    concurrency: input.number({ default: 2, min: 1, max: 8 }),
  },
})
