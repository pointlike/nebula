import { profile } from "../shared/work.ts"

export const catalog = [
  { sku: "PACK", name: "Trail pack", priceCents: 8900 },
  { sku: "SHELL", name: "Windbreaker", priceCents: 6450 },
  { sku: "STOVE", name: "Camp stove", priceCents: 2500 },
  { sku: "HEADLAMP", name: "Headlamp", priceCents: 1250 },
  { sku: "MUG", name: "Summit enamel camp mug", priceCents: 2400 },
]

// Recreate the same checkout ledger in independent runs and on replay.
// Changing the partition count only changes how the ledger is divided.
export function orderBatch() {
  let state = profile.seed
  function draw(limit: number) {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0
    return Math.floor(state / 2 ** 32 * limit)
  }
  return Array.from({ length: 1000 }, (_, i) => {
    const { sku, priceCents } = catalog[draw(catalog.length)]
    const grossCents = priceCents * (draw(5) === 0 ? 2 : 1)
    const refundCents = draw(20) === 0 ? priceCents : 0
    return { id: 100001 + i, sku, grossCents, refundCents }
  })
}

export function totals(rows: ReturnType<typeof orderBatch>) {
  let grossCents = 0, refundCents = 0
  for (const row of rows) {
    grossCents += row.grossCents
    refundCents += row.refundCents
  }
  return { orders: rows.length, grossCents, refundCents, netCents: grossCents - refundCents }
}
