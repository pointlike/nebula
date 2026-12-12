import assert from "node:assert/strict"
import { cart } from "./index.mjs"

assert.deepEqual(cart([125, 75]), { cents: 200, label: "2 items: $2.00" })
