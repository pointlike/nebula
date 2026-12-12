import assert from "node:assert/strict"
import { tax } from "./index.mjs"

assert.equal(tax(99), "Tax: $0.08")
