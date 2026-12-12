import assert from "node:assert/strict"
import { receipt } from "nebula-shop"

assert.equal(receipt([100, 150]), "2 items: $2.50\nTax: $0.20")
