# Build and verify a release

For a first run, follow [Install Nebula](docs/getting-started/installation.md).
This page covers the longer, independent builds used to prepare a release.
No step here publishes anything.

## Build locally

From a trusted Git checkout on a Unix host with Go 1.26+, Node.js 22.18+,
npm and `env` on `PATH`, choose a **new** directory under an existing parent:

```sh
node scripts/release.mjs ../nebula-release
(cd ../nebula-release && sha256sum -c SHA256SUMS)
```

The directory gets the native `nebula` executable, `nebula-sdk-<version>.tgz`,
`VERSION` (from `package.json`), `LICENSE`, `THIRD_PARTY_NOTICES.txt`
and `SHA256SUMS`.
For a repeatable comparison use the same source, target and Go, Node and npm
versions. Both builds generate the dashboard from source using
`web/package-lock.json` before Go embeds it in the CLI.

The script collects licenses and notices from Go, the CLI's dependency
modules and the dashboard build. If your Go distribution installs its
license outside `GOROOT` and `/usr/share/licenses/go`, set
`NEBULA_GO_LICENSE` to the path of its license file. Review the notices
when dependencies change.

The script stages current sources, including new non-ignored files in the
build and test directories. It rejects symlinks and excludes `.git`,
`node_modules` and generated dashboard and preview bundles. A direct build
warms the Go and npm caches. With warm caches, set
`GOPROXY=off npm_config_offline=true` to require offline dependency
resolution. Use a writable, executable `TMPDIR` for the temporary projects
and artifact store.

The bootstrap CLI runs [the self-build](examples/self.ts) with `--allow-exec`
and only the staged source as `--source`. A private workspace builds and tests
the dashboard offline, builds the CLI, runs `go test ./...` and `npm test`,
and packs the SDK. The script exports the results, checks both against
the direct build by SHA-256, then exercises
`init`, `describe`, `check`, `dev --json` and `run` with just the exported
CLI on `PATH`. Finally it installs the local tarball in the starter, using
the repository lockfile for the TypeScript tools, and runs the starter's
type check and simulation test.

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

## Prepare GitHub assets

Start with a clean checkout of the intended commit. Run the build above
on the target platform. For **Linux x86-64**, use GNU tar and coreutils
from the repository root to prepare a separate upload directory:

```sh
(
  set -eu
  cd ../nebula-release
  sha256sum -c SHA256SUMS
  version=$(cat VERSION)
  archive="nebula-$version-linux-amd64.tar.gz"
  sdk="nebula-sdk-$version.tgz"
  mkdir ../nebula-assets
  tar --mtime=@0 --owner=0 --group=0 --numeric-owner \
    -czf "../nebula-assets/$archive" nebula VERSION LICENSE THIRD_PARTY_NOTICES.txt
  cp "$sdk" ../nebula-assets/
  cd ../nebula-assets
  sha256sum "$archive" "$sdk" > SHA256SUMS
  sha256sum -c SHA256SUMS
)
```

The public checksums cover the two downloads. The local checksums cover
the unpacked release directory. Test the [download instructions](docs/getting-started/installation.md#from-a-release)
in a fresh directory before distribution.

For **v0.1.0**, mark the GitHub release as a **pre-release**. Include the
target OS and architecture, source commit, checks performed and any known
limits. Link the first pipeline and Playground at the tagged revision.
Attach the archive, SDK tarball and public `SHA256SUMS` together. The
SDK can be installed from the tarball without publishing it to npm.

## Compatibility and recovery

Before 1.0, use matching CLI and SDK builds. Keep the binary with
its [backup](docs/operations/storage.md#check-back-up-and-restore-sqlite),
including the artifacts. Keep the original sources and grants too.
Even two builds reporting `0.1.0` and the same storage and history epochs
can embed different SDKs. A pending run may stop at `pipeline digest mismatch`.
Resume it with the original binary. Finish or cancel pending work before
replacing a coordinator unless that exact upgrade has been verified. A
breaking development build requires a new database and republication from
source. Never run two coordinators against a restored copy and the original
with access to the same external effects.

`nebula version --json` describes the build, supported agent protocols
and storage/history epochs. The release script checks the build label
against `package.json`. For distinct experimental builds use, for example,
`npm run build:cli -- -ldflags '-X nebula/internal/release.version=0.1.1-rc.1'`.
Use an explicit output path with `-o` to keep multiple builds.

Nebula negotiates **protocol v6** with **v5** fallback. Compatible
agents can roll independently. Legacy v5 agents report transport liveness
only; check their local state and receipt spool before replacement. The
manifest is a compatibility declaration. Verify binary checksums separately.
An epoch change blocks a rolling upgrade. Keep one coordinator build across
HA replicas: an older coordinator may ignore newer maintenance holds. Follow
the [deployment runbook](deploy/README.md#maintenance) for quiescing,
upgrades, credential rotation and a matched PostgreSQL, S3 and agent restore.
Record the agent epoch files with receipts; an agent rejects older epochs.

For [process handlers](examples/extensions/README.md), preserve an exact
copy of every granted directory alongside the release, including file
execute bits and fixtures. Retain the host tools needed to run it. Compare
`nebula extension check DIR --json` digests on execution hosts before
deployment. Run `nebula extension test DIR` with test dependencies.
Remote work requires v6 and an exact installation match. Check
`nebula extensions` and `nebula extension inspect HANDLER` after reconnect.
Agent upgrades require a stable capability fingerprint. Treat bundle
changes as a separate deployment: drain outstanding runs, including
sleepers, before changing the coordinator's grant set. Every HA replica
needs the same grants.

For [credential providers](examples/providers/README.md), retain the
provider bundle and `--bindings` configuration with the deployment.
Protect bootstrap credentials separately on execution hosts. Run
`nebula provider check DIR --json` and `nebula provider test DIR` against
fixtures. To exercise live access on a worker, use
`nebula resource check NAME --bindings FILE --extension DIR` with test
credentials. This can acquire and revoke a real lease.

Check `nebula resources`, `nebula secrets list` and `nebula doctor` after
reconnect. Use `nebula resource inspect NAME --agent ID` to preview a loss
of capacity. Older v6 agents without binding support cannot take bound
jobs. Coordinate contract changes across all replicas and workers. A value
rotation behind the same selector preserves the profile. A new selector,
provider implementation or resource contract requires a new profile.
Retain the original until its work has drained. After a hard stop, check
the issuer for outstanding leases and the worker for abandoned private files.

## Release validation

For release validation, run `npm run build:dashboard` in a clean checkout
before `go vet ./...`, `go test -race ./...` and `go mod tidy -diff`.
The self-build uses separate temporary directories. Run `npm ci` and
`npm run test:pack` to check the packed SDK as well. The
[bounded workload](benchmarks/stability.md) and [real kernel build](examples/linux/README.md)
are separate opt-in checks.

### Production qualification

Run [the qualification suite](benchmarks/qualification/README.md) from
the repository root with a local Docker Engine and its two images cached.
`npm run qualify` builds a disposable CLI and runs the smoke profile,
including failover and a stopped shared restore.
On a dedicated host, `npm run --silent qualify -- --profile standard --json`
also builds and installs both release artifacts, checks a compatible
prior CLI, verifies replication and compares benchmark samples.
Keep the JSON report and stderr alongside the release checksums. Compare
the hashes with the artifacts being shipped. A smoke pass covers only
the shorter profile.

### Shared backend checks

The Go suite skips external services by default. To include them, point
`NEBULA_TEST_POSTGRES` at a disposable PostgreSQL 14+ database with permission
to create schemas. Supply `NEBULA_TEST_S3_ENDPOINT`, `NEBULA_TEST_S3_BUCKET`,
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and, if needed, `AWS_REGION` and
`AWS_SESSION_TOKEN` for a disposable bucket supporting conditional deletes.
These are test settings, separate from the [service configuration](deploy/README.md#configuration-and-trust).

```sh
go test -race -count=1 -p 2 ./...
```

PostgreSQL tests use isolated schemas. On Unix, `TestPostgresHAFleet`
kills or suspends a coordinator subprocess after a visible effect and
checks the successor and the resumed stale process. `TestS3Endpoint` uses
random prefixes under `nebula-tests/` and verifies real multipart transfers,
conditional publication and conditional deletion. Review the
[failure measurements](benchmarks/verification.md#milestone-19-shared-infrastructure)
and repeat the [deployment smoke test](deploy/README.md#verify-and-recover-service)
through the intended load balancer before rollout.
