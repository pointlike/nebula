import { all, pipeline } from "@nebula/sdk"
import { lineCount, log, readText, sha256 } from "@nebula/sdk/steps"

export default pipeline("manifest", async (input: { label: string } | null) => {
  const text = readText()
  const { digest, lines } = await all({ digest: sha256(text), lines: lineCount(text) })
  if (lines === 0) throw new Error("Cannot publish an empty manifest")
  const label = input?.label ?? "document"
  await log(`${label}: ${lines} lines`)
  return { label, digest, lines }
})
