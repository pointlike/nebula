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
