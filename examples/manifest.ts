import { all, input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

const tag = pipeline("tag", (version: string) => `v${version}`)
const archive = pipeline("archive", async (tag: string, arch: string) => {
  const file = `app-${tag}-${arch}.tar.gz`
  await log(`Planned ${file}`)
  return file
})

export default pipeline("manifest", async ({ version }) => {
  const release = tag(version)
  const files = await all({ linux: archive(release, "linux-x64"), mac: archive(release, "mac-arm64") })
  await log("Manifest ready")
  return files
}, {
  inputs: { version: input.string({ default: "1.0", pattern: "^[0-9]+\\.[0-9]+$" }) },
})
