import { environment } from "@nebula/sdk"

// Pin now for the same toolchain across runs. A tag like "gcc:15" would
// instead be resolved once on first use in each run.
export const builder = environment("builder", {
  image: "gcc@sha256:153dc8ba4da632a9f113a39462b37232aeae478ec5d47e0b6d909bece4a65511",
})
