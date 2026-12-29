import { input, pipeline } from "@nebula/sdk"
import { snapshot, workspace } from "@nebula/sdk/build"

// scripts/release.mjs uses the same commands for the independent bootstrap.
export const buildDashboard = ["npm", "run", "build:dashboard"] as const
export const buildCLI = [
  "go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-ldflags=-s -w",
  "-o", "out/nebula", "./cmd/nebula",
] as const
export const packSDK = ["npm", "--silent", "run", "pack:sdk", "--", "--pack-destination", "out"] as const

export default pipeline("self", caches => {
  // Host steps have a private HOME. Reuse just the local tool caches,
  // without copying them into the source tree or downloading dependencies.
  const go = [
    "env", `GOCACHE=${caches.go}`, `GOMODCACHE=${caches.modules}`,
    "CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOWORK=off", "GOPROXY=off",
  ] as const
  return workspace(snapshot("."), async ws => {
    await ws.exec("build-dashboard", [
      "env", `npm_config_cache=${caches.npm}`, "npm_config_offline=true", ...buildDashboard,
    ])
    await ws.exec("test-dashboard", ["npm", "--prefix", "web", "test"])
    await ws.exec("build-cli", [...go, ...buildCLI])
    await ws.exec("test-go", [...go, "go", "test", "-mod=readonly", "-trimpath", "-count=1", "-p", "2", "./..."])
    await ws.exec("install-sdk-tools", [
      "npm", "ci", "--offline", "--cache", caches.npm, "--ignore-scripts", "--no-audit", "--no-fund",
    ])
    await ws.exec("test-sdk", ["npm", "test"])
    await ws.exec("pack-sdk", packSDK)
    // npm ci creates symlinks. Capture only the CLI and the packed SDK.
    return ws.snapshot(["out"])
  })
}, {
  inputs: { go: input.string(), modules: input.string(), npm: input.string() },
})
