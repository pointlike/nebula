import { all, input, pipeline } from "@nebula/sdk"
import { lineCount, sha256 } from "@nebula/sdk/steps"

export default pipeline("build", async ({ text }) => {
  const [lines, digest] = await all([lineCount(text), sha256(text)])
  return { lines, digest }
}, {
  title: "Fingerprint text",
  inputs: { text: input.string({ default: "Hello, Nebula!" }) },
})
