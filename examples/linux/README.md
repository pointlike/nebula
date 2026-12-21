# Build Linux 6.18 with Nebula

This is an opt-in, real x86-64 kernel build. Run the commands from the
repository root. The [pipeline](../linux.ts) and [native control](native.ts)
run the same [recipe](recipe.ts):

1. Check the compressed archive against the pinned kernel.org SHA-256, then
   unpack it once in a private directory. Only the archive goes in `--source`;
   the extracted tree contains symlinks and never enters the artifact store.
2. Run Make `tinyconfig` in two clean `O=` directories, turn `CONFIG_PRINTK`
   off for `tiny` and on for `printk`, and run `olddefconfig` and `bzImage`.
   Builds are serial; each object tree is removed before the next build.
3. Keep `images/{tiny,printk}/{bzImage,.config}` and `images/SHA256SUMS`.
   Nebula verifies a fresh copy of the output artifact: file checksums,
   effective config flags, x86 boot signatures and different image bytes.
   This checks the build products; it does not boot a VM.

To check the orchestration without downloading Linux or running Make:

```sh
nebula dev examples/linux.ts --fixtures examples/linux/fixtures.json --once
```

The [fixture](fixtures.json) supplies both snapshots in order, all workspace
commands by handler, and the final check by name. To try a failure, add
`"bzImage-printk": { "error": "compiler failed" }` to `steps`. This tests
the control flow; only a real build checks the kernel images.

Use an x86-64 Linux worker with the standard kernel build tools on `PATH`:
GNU Make, GCC, binutils, bash, bc, bison, flex, Perl, libelf and OpenSSL
development files, GNU tar, xz, gzip, coreutils, grep, sed, awk and diffutils.
Use an executable filesystem without spaces or colons in the path. Allow
about **4 GiB free and 150,000 inodes** for one trial including archive
copies. If using tmpfs, budget that space in RAM alongside the compiler.
The workspace requests 3 GiB disk and 2 GiB memory for placement; these
requests are not filesystem quotas.

## Prepare once

To build the CLI, install [Go, Node.js and npm](../../README.md#build-from-source).
Use a private scratch directory on the chosen filesystem (`mktemp` honors
`TMPDIR`). If you already have the archive, use its directory as `src` and
skip the download. The pin comes from the official
[checksum manifest](https://cdn.kernel.org/pub/linux/kernel/v6.x/sha256sums.asc).

```sh
root=$(mktemp -d)
src="$root/source"
mkdir "$src"
curl -fL --proto '=https' https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.tar.xz \
  -o "$src/linux-6.18.tar.xz"
(cd "$src" && echo '9106a4605da9e31ff17659d958782b815f9591ab308d03b0ee21aad6c7dced4b  linux-6.18.tar.xz' | sha256sum -c -)
npm run build:cli -- -o "$root/nebula"
```

## Native control and standalone run

The control needs Node 22.18+ and a new destination directory. It logs
per-command wall times. Both modes use `make -j3` by default. For a smaller
worker, pass `1` as the last native argument and `--input '{"jobs":1}'` to
`nebula run` (integers 1–4). `--jobs 1` limits Nebula steps, not Make.

```sh
time node examples/linux/native.ts "$src" "$root/native"

time "$root/nebula" run --db "$root/local.db" --id linux-local --timeout 1h \
  --jobs 1 --allow-exec --source "$src" --artifacts "$root/local-objects" \
  examples/linux.ts > "$root/local.json"
```

Export the returned tree to a new directory and compare all four files
and their manifest. These commands use `jq` to read the tree digest.

```sh
compare_images() {
  digest=$(jq -er .digest "$root/$1.json") || return
  "$root/nebula" export --artifacts "$root/$1-objects" "$digest" "$root/$1" &&
    (cd "$root/$1/images" && sha256sum --strict -c SHA256SUMS) &&
    diff -r "$root/native/images" "$root/$1/images"
}
compare_images local
```

## Coordinator and separate worker

For a loopback trial, run these in three terminals with the same `root`
path. Use the prepared `src` on the coordinator. `--no-local-exec` sends
all build and verification commands to the worker. Set both timeouts.

```sh
# Coordinator
openssl rand -hex 32 > "$root/agent-token"
NEBULA_AGENT_TOKEN=$(cat "$root/agent-token") "$root/nebula" serve \
  --listen 127.0.0.1:7331 --timeout 1h --db "$root/remote.db" \
  --source "$src" --artifacts "$root/remote-objects" --allow-exec --no-local-exec

# Worker
NEBULA_AGENT_TOKEN=$(cat "$root/agent-token") "$root/nebula" agent \
  --connect http://127.0.0.1:7331 --name kernel --dir "$root/worker" \
  --cpu 3 --slots 1 --disk-mib 3072 --memory-mib 2048 --allow-exec

# Submit in the original shell
time "$root/nebula" run --remote --server http://127.0.0.1:7331 \
  --id linux-remote --timeout 1h --jobs 1 examples/linux.ts > "$root/remote.json"
compare_images remote
```

Stop the worker and coordinator with Ctrl-C after the run. Use fresh scratch
paths and run IDs for repeat measurements. Keep the toolchain, filesystem,
job count and host load comparable. The recipe fixes build identity and time;
compiler and linker versions still affect the bytes. Shell `time` includes
setup, extraction, both builds, verification and cleanup. For Nebula it also
includes snapshotting, journaling and any worker transfer. Use
`nebula inspect --db "$root/local.db" --id linux-local` to break out the
individual Make steps. Exports and the initial download are outside the timer.
