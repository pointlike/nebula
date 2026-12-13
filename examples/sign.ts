import { extension, pipeline, resource } from "@nebula/sdk"

const sign = extension("release.sign", {
  resourceFiles: { SIGNER: resource("releases", "hmac.signer/v1") },
  input(value) {
    if (typeof value !== "string" || !value) throw new Error("Expected a release name")
    return value
  },
  output(value) {
    if (typeof value !== "string" || !/^[0-9a-f]{64}$/.test(value)) throw new Error("Invalid signature")
    return value
  },
})

export default pipeline("sign-release", async (version: string | null) => sign(version ?? "v1.0.0"))
