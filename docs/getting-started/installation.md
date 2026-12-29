# Install Nebula

[Documentation](../README.md) · [First pipeline](first-pipeline.md) · [Playground](playground.md)

The `nebula` executable includes the dashboard and the runtime for
TypeScript and JavaScript. The CLI alone is enough for the
[first pipeline](first-pipeline.md). Add the SDK later for editor
support and Node.js tests.

## From source

Use a trusted checkout, Go 1.26+, Node.js 22.18+ and npm. From the
repository root in a Unix shell:

```sh
npm run build:cli
export PATH="$PWD:$PATH"
nebula version --json
```

The first build installs the locked dashboard dependencies, builds the
frontend and embeds it in the CLI. You should see `"version":"0.1.0"`.
To keep using this build after you close the shell, copy `./nebula` into
a directory on your `PATH`.

## From a release

When a GitHub release provides binaries, choose the archive for your
operating system and processor. For example, on **Linux x86-64**, the
v0.1.0 files would be:

- `nebula-0.1.0-linux-amd64.tar.gz` — the CLI, version, license and notices
- `SHA256SUMS` — checksums for the downloads
- `nebula-sdk-0.1.0.tgz` — optional types and Node.js support

In the download directory, run:

```sh
sha256sum --check --ignore-missing SHA256SUMS
```

Check that each downloaded archive reports `OK` before extracting it.
`--ignore-missing` skips the SDK if you only downloaded the CLI.

```sh
mkdir -p "$HOME/.local/bin"
tar -xzf nebula-0.1.0-linux-amd64.tar.gz -C "$HOME/.local/bin" nebula
export PATH="$HOME/.local/bin:$PATH"
nebula version --json
```

Keep `LICENSE` and `THIRD_PARTY_NOTICES.txt` from the archive when
redistributing the binary.

## Optional: install the SDK in a project

Use the tarball from the same release as your CLI. To create one from
source, run these commands in the **Nebula checkout**:

```sh
npm ci
npm run pack:sdk
```

Then, in a **project created by `nebula init`**, replace the path with
the location of your tarball:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
npm run check
npm test
```

Use `npm run check` for TypeScript errors and `nebula check` to validate
pipeline declarations in the embedded runtime.

**Keeping a run for later?** Save the exact CLI, source and grants
used to start it. The version string alone doesn't establish replay
compatibility. See [recovery](../../RELEASE.md#compatibility-and-recovery).
