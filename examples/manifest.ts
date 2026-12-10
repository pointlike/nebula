import { all, pipeline, step } from "@nebula/sdk"

const readText = step<void, string>("readText")
const sha256 = step<string, string>("sha256")
const lineCount = step<string, number>("lineCount")
const log = step<string>("log")

export default pipeline("manifest", async (input: { label: string } | null) => {
  const text = readText()
  const [digest, lines] = await all([sha256(text), lineCount(text)])
  if (lines === 0) throw new Error("Cannot publish an empty manifest")
  const label = input?.label ?? "document"
  await log(`${label}: ${lines} lines`)
  return { label, digest, lines }
})
