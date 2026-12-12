# Build a local release

From a trusted Git checkout on a Unix host with Go 1.26+, Node.js 22.18+,
npm and `env` on `PATH`, choose a **new** directory under an existing parent:

```sh
node scripts/release.mjs ../nebula-release
(cd ../nebula-release && sha256sum -c SHA256SUMS)
```

The directory gets the native `nebula` executable, `nebula-sdk-<version>.tgz`,
`VERSION` (from `package.json`) and `SHA256SUMS`. Nothing is published.
For a repeatable comparison use the same source, target and Go, Node and npm
versions. The build uses the checked-in dashboard assets.

The script stages current sources, including new non-ignored files in the
build and test directories. It rejects symlinks and excludes `.git` and
`node_modules`. A direct build warms the Go and npm caches. With warm caches,
set `GOPROXY=off npm_config_offline=true` to require offline dependency
resolution. Use a writable, executable `TMPDIR` for the temporary projects
and artifact store.

The bootstrap CLI runs [the self-build](examples/self.ts) with `--allow-exec`
and only the staged source as `--source`. A private workspace builds the CLI,
runs `go test ./...` and `npm test`, and packs the SDK. The script exports
the results, checks both against the direct build by SHA-256, then exercises
`init`, `check` and `run` with just the exported CLI on `PATH`. Finally it
installs the local tarball in the starter, using the repository lockfile for
the TypeScript tools, and runs the starter's type check and simulation test.

## Install from the verified directory

```sh
release=$(cd ../nebula-release && pwd)
export PATH="$release:$PATH"
nebula init first-job
cd first-job
nebula check
nebula run build.ts
# Optional authoring tools and tests
npm install --save-dev "$release/nebula-sdk-$(cat "$release/VERSION").tgz"
npm run check
npm test
```

The CLI includes the runtime SDK and dashboard. The tarball supplies
editor types and Node simulation. The version comes from the source
package; different development builds can have the same version. Record
the Git commit, toolchain versions and checksums with a build you deploy.

## Compatibility and recovery

Before 1.0, use matching CLI, agent and SDK builds. Keep the binary with
its [backup](README.md#check-back-up-and-restore), including the artifacts.
To recover an existing run, use that build and its original grants. A
breaking development build requires a new database and republication from
source. Never run two coordinators against a restored copy and the original
with access to the same external effects.

The target for 1.0 is a versioned public SDK and CLI contract. Within a
major version, preserve documented calls and commands, announce protocol
changes with their required upgrade order, and require a tested migration
and restore procedure for storage changes. Release notes should state which
versions can resume in-flight runs. Until that is established, finish or
cancel outstanding work before upgrading.

For release validation, use a clean checkout, rebuild the
[dashboard](README.md#develop-the-dashboard) and check for generated
changes. Run `go vet ./...`, `go test -race ./...`, `go mod tidy -diff`
and `npm run test:pack` in addition to the self-build. The
[bounded workload](benchmarks/stability.md) and [real kernel build](examples/linux/README.md)
are separate opt-in checks.
