import { pipeline, step } from "@nebula/sdk"

type Order = { lines: { quantity: number; cents: number }[]; taxBasisPoints: number }
type Invoice = { subtotal: number; tax: number; total: number }

const invoice = step<(order: Order) => Invoice>("billing.invoice")

export default pipeline("invoice", async (order: Order | null) =>
  invoice(order ?? { lines: [{ quantity: 3, cents: 199 }], taxBasisPoints: 825 }),
)
