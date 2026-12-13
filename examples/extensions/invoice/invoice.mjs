// Integer cents throughout. Round tax on the subtotal, half up.
import { readFileSync } from "node:fs"

function integer(value) {
  if (!Number.isSafeInteger(value) || value < 0) throw new RangeError()
  return value
}

function invoice({ lines, taxBasisPoints }) {
  if (!Array.isArray(lines) || !lines.length || integer(taxBasisPoints) > 10_000) throw new RangeError()
  let subtotal = 0
  for (const { quantity, cents } of lines) {
    subtotal = integer(subtotal + integer(quantity) * integer(cents))
  }
  const tax = Number((BigInt(subtotal) * BigInt(taxBasisPoints) + 5_000n) / 10_000n)
  return { subtotal, tax, total: integer(subtotal + tax) }
}

try {
  const request = JSON.parse(readFileSync(0, "utf8"))
  console.log(JSON.stringify(invoice(request.input)))
} catch {
  console.error("Expected invoice lines in whole cents and a tax rate of 0–10,000 basis points")
  process.exitCode = 2
}
