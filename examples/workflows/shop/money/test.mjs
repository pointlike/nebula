import assert from "node:assert/strict"
import { dollars } from "./index.mjs"

assert.equal(dollars(5), "$0.05")
