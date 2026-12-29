import { pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"
import { signal } from "@nebula/sdk/events"

const review = signal("review", value => {
  if (value !== "approve") throw Error("Expected approval")
  return value
})

export default pipeline("release", async () => {
  const bundle = await exec("package", {
    input: snapshot("."),
    argv: ["sh", "-ec", 'read -r name < shop/title.txt; echo "$name" > bundle; echo packaged'],
    outputs: ["bundle"],
  })
  const receipt = await review({ key: "stable", timeout: "1d" })
  if (receipt.status === "timeout") throw Error("Review expired")
  const published = await exec("publish", {
    input: bundle,
    argv: ["sh", "-ec", 'read -r name < bundle; echo "stable: $name" > release.txt; echo published'],
    outputs: ["release.txt"],
  })
  return { decision: receipt.data, digest: published.digest }
})
