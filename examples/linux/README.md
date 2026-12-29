# Build Linux 6.18 with Nebula

[Documentation](../../docs/README.md) · [Build guide](../../docs/guides/builds.md) · [Installation](../../docs/getting-started/installation.md)

Run these commands from the repository root with `nebula` on your `PATH`.
To preview the x86-64 kernel build without downloading Linux or running Make:

```sh
nebula dev examples/linux.ts --fixtures examples/linux/fixtures.json --once
```

The [fixture](fixtures.json) supplies both snapshots in order, workspace
commands by handler and the final check by name. To try a failure, add
`"bzImage-printk": { "error": "compiler failed" }` to `steps`. The preview
tests the control flow. A real build also checks the kernel images.

## What the build does

The [pipeline](../linux.ts) and [native control](native.ts) run the same
[recipe](recipe.ts):

1. Check the compressed archive against the pinned kernel.org SHA-256, then
   unpack it once in a private directory. Grant `--allow-read` on a directory
   containing only the archive. The extracted tree contains symlinks and
   never enters the artifact store.
2. Run Make `tinyconfig` in two clean `O=` directories, turn `CONFIG_PRINTK`
   off for `tiny` and on for `printk`, and run `olddefconfig` and `bzImage`.
   Builds are serial; each object tree is removed before the next build.
3. Keep `images/{tiny,printk}/{bzImage,.config}` and `images/SHA256SUMS`.
   Nebula verifies a fresh copy of the output artifact: file checksums,
   effective config flags, x86 boot signatures and different image bytes.
   No VM boots during verification.

## Prepare a real build

Use trusted code and sources: `--allow-exec` grants host command access.

On an x86-64 Linux worker, install the standard kernel build tools:
GNU Make, GCC, binutils, bash, bc, bison, flex, Perl, libelf and OpenSSL
development files, GNU tar, xz, gzip, coreutils, grep, sed, awk and diffutils.
Choose an executable filesystem without spaces or colons in the path. Allow
about **4 GiB free and 150,000 inodes** for one trial including archive
copies. If using tmpfs, budget that space in RAM alongside the compiler.
The workspace requests 3 GiB disk and 2 GiB memory for placement. Disk
usage can exceed that reservation.

Use a private scratch directory (`mktemp` honors `TMPDIR`). Put only the
archive in `src`. If you already have it, copy it there and skip `curl`.
The pin comes from the official
[checksum manifest](https://cdn.kernel.org/pub/linux/kernel/v6.x/sha256sums.asc).

```sh
root=$(mktemp -d)
src="$root/source"
mkdir "$src"
curl -fL --proto '=https' https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.tar.xz \
  -o "$src/linux-6.18.tar.xz"
(cd "$src" && echo '9106a4605da9e31ff17659d958782b815f9591ab308d03b0ee21aad6c7dced4b  linux-6.18.tar.xz' | sha256sum -c -)
```

## Native control and standalone run

The control needs Node 22.18+ and a new destination directory. It logs
per-command wall times. Both modes use `make -j3` by default. For a smaller
worker, pass `1` as the last native argument and `--input '{"jobs":1}'` to
`nebula run` (integers 1–4). `--jobs 1` limits concurrent Nebula steps.

```sh
time node examples/linux/native.ts "$src" "$root/native"

time nebula run --db "$root/local.db" --id linux-local --timeout 1h \
  --jobs 1 --allow-exec --allow-read "$src" --artifacts "$root/local-objects" \
  examples/linux.ts > "$root/local.json"
```

Export the returned tree to a new directory and compare all four files
and their manifest. These commands use `jq` to read the tree digest.

```sh
compare_images() {
  digest=$(jq -er .digest "$root/$1.json") || return
  nebula export --artifacts "$root/$1-objects" "$digest" "$root/$1" &&
    (cd "$root/$1/images" && sha256sum --strict -c SHA256SUMS) &&
    diff -r "$root/native/images" "$root/$1/images"
}
compare_images local
```

## Coordinator and separate worker

For a loopback trial, use three terminals. In the original shell, prepare
separate client and worker tokens and print the scratch path:

```sh
openssl rand -hex 32 > "$root/client-token"
openssl rand -hex 32 > "$root/agent-token"
printf '%s\n' "$root"
```

In the other two terminals set `root` to that path. Start the coordinator
first. It snapshots the archive; `--no-local-exec` sends build and verification
commands to the worker. Set a one-hour timeout on both coordinator and submission.

```sh
# Second terminal: coordinator
NEBULA_TOKEN=$(cat "$root/client-token") \
NEBULA_AGENT_TOKEN=$(cat "$root/agent-token") nebula serve \
  --listen 127.0.0.1:7331 --timeout 1h --db "$root/remote.db" \
  --allow-read "$root/source" --artifacts "$root/remote-objects" --allow-exec --no-local-exec
```

```sh
# Third terminal: worker
NEBULA_AGENT_TOKEN=$(cat "$root/agent-token") nebula agent \
  --connect http://127.0.0.1:7331 --name kernel --dir "$root/worker" \
  --cpu 3 --slots 1 --disk-mib 3072 --memory-mib 2048 --allow-exec
```

```sh
# Original shell: submit and compare
(
  export NEBULA_TOKEN=$(cat "$root/client-token")
  time nebula run --remote --server http://127.0.0.1:7331 \
    --id linux-remote --timeout 1h --jobs 1 examples/linux.ts > "$root/remote.json"
)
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
