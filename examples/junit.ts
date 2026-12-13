import { extension, pipeline } from "@nebula/sdk"

const summary = extension("ci.junit", {
  input(value) {
    if (typeof value !== "string") throw new Error("Expected XML")
    return value
  },
  output(value) {
    const { total, failed, skipped } = value as Record<string, number>
    if (![total, failed, skipped].every(n => Number.isSafeInteger(n) && n >= 0) || failed + skipped > total) {
      throw new Error("Invalid test counts")
    }
    return { total, failed, skipped }
  },
})

export default pipeline("test-report", async (xml: string | null) => {
  const counts = await summary(xml ?? '<testsuite><testcase name="boot"/><testcase name="io"><failure/></testcase></testsuite>')
  return { ...counts, passed: counts.total - counts.failed - counts.skipped }
})
