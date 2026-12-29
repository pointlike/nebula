import { input, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"
import { run, signal } from "@nebula/sdk/events"
import { log } from "@nebula/sdk/steps"

export const reviewed = signal("release.reviewed", decision => {
  if (decision !== "approve" && decision !== "reject") throw Error("Expected approve or reject")
  return decision
})

export default pipeline("release", async ({ channel }) => {
  const runId = run.id
  const candidate = await exec("package", {
    input: snapshot("."),
    argv: ["sh", "-ec", "mkdir dist; npm pack --offline --ignore-scripts --pack-destination dist"],
    outputs: ["dist"],
  })
  await exec("smoke-test", {
    input: candidate,
    argv: ["sh", "-ec", "tar -xzf dist/*.tgz; node package/receipt/test.mjs"],
  })
  await log(JSON.stringify({ runId, key: channel, digest: candidate.digest }))
  const review = await reviewed({ key: channel, timeout: "10m" })
  if (review.status === "timeout") return { channel, outcome: "expired" } as const
  if (review.data === "reject") return { channel, outcome: "rejected" } as const

  // Publish the exact reviewed bytes and checksums as an exportable tree.
  try {
    const artifact = await exec("publish", {
      input: candidate,
      argv: ["sh", "-ec", 'mv dist "$1"; cd "$1"; sha256sum ./*.tgz > SHA256SUMS', "publish", channel],
      outputs: [channel],
    })
    return { channel, outcome: "published", artifact } as const
  } catch (error) {
    await log(`Publication failed for ${channel}; candidate ${candidate.digest}`)
    throw error
  }
}, {
  inputs: { channel: input.enum(["stable", "canary"], { default: "stable" }) },
})
