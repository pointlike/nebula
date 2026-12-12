// Shared by the SDK pipeline and the native control. No host APIs here.
export const archive = "linux-6.18.tar.xz"
// https://cdn.kernel.org/pub/linux/kernel/v6.x/sha256sums.asc
const sha256 = "9106a4605da9e31ff17659d958782b815f9591ab308d03b0ee21aad6c7dced4b"
export const jobLimits = { min: 1, max: 4, default: 3 }

export type Command = readonly [string, ...string[]]
type Stage = [name: string, argv: Command]

export function recipe(jobs: number): Stage[] {
  if (!Number.isInteger(jobs) || jobs < jobLimits.min || jobs > jobLimits.max) {
    throw new RangeError(`jobs must be an integer from ${jobLimits.min} to ${jobLimits.max}`)
  }
  const stages: Stage[] = [
    ["verify-source", ["sh", "-ec", `echo '${sha256}  ${archive}' | sha256sum --strict -c -`]],
    ["extract", ["sh", "-ec", `
      mkdir src images
      XZ_OPT=-T1 tar -xJf "$1" -C src --strip-components=1
      rm "$1"
    `, "extract", archive]],
  ]

  // Separate, clean O= trees. Discard each object tree before starting the
  // next one, keeping just the image and the final Kconfig decisions.
  for (const variant of ["tiny", "printk"]) {
    const out = `out-${variant}`
    const make = [
      "make", "-s", `-j${jobs}`, "-C", "src", `O=../${out}`, "ARCH=x86_64",
      "KBUILD_BUILD_USER=nebula", "KBUILD_BUILD_HOST=builder", "KBUILD_BUILD_VERSION=1",
      "KBUILD_BUILD_TIMESTAMP=2025-11-30T00:00:00Z", "LOCALVERSION=",
    ] as const
    stages.push(
      [`tinyconfig-${variant}`, [...make, "tinyconfig"]],
      [`configure-${variant}`, [
        "src/scripts/config", "--file", `${out}/.config`, "--enable", "EXPERT",
        variant === "printk" ? "--enable" : "--disable", "PRINTK",
      ]],
      [`olddefconfig-${variant}`, [...make, "olddefconfig"]],
      [`bzImage-${variant}`, [...make, "bzImage"]],
      [`collect-${variant}`, ["sh", "-ec", `
        mkdir "images/$1"
        mv "$2/arch/x86/boot/bzImage" "$2/.config" "images/$1/"
        rm -r "$2"
        cd images
        sha256sum "$1/bzImage" "$1/.config" >> SHA256SUMS
      `, "collect", variant, out]],
    )
  }
  return stages
}

// x86 boot protocol: boot_flag (55 aa) at 0x1fe and "HdrS" at 0x202.
export const verify: Command = ["sh", "-ec", `
  cd images
  sha256sum --strict -c SHA256SUMS
  grep -Fx '# CONFIG_PRINTK is not set' tiny/.config
  grep -Fx 'CONFIG_PRINTK=y' printk/.config
  for dir in tiny printk; do
    grep -Fx 'CONFIG_X86_64=y' "$dir/.config"
    image="$dir/bzImage"
    test "$(stat -c %s "$image")" -gt 65536
    case $(od -An -tx1 -j510 -N8 "$image" | tr -d ' ') in
      55aa????48647253) ;;
      *) echo "$image: invalid x86 boot header" >&2; exit 1 ;;
    esac
  done
  if cmp -s tiny/bzImage printk/bzImage; then
    echo "Expected distinct kernel images" >&2
    exit 1
  fi
`]
