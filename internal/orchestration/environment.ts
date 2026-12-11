export type EnvironmentOptions = {
  image: string
  /** Container network access. Defaults to "none". */
  network?: "none" | "bridge"
}

/** The complete, portable request. Only the execution host can pin an image. */
export type EnvironmentSpec = Readonly<Required<EnvironmentOptions> & { name: string }>
declare const target: unique symbol
export type Environment = EnvironmentSpec & {
  readonly [target]: "image"
  /** Substitute this named environment for one simulation only. */
  readonly replaceWith: (target: Environment | LocalEnvironment) => EnvironmentOverride
}

export type LocalEnvironment = {
  readonly [target]: "local"
  readonly name: "local"
  readonly image?: never
  readonly network?: never
}
export type EnvironmentOverride = {
  readonly requested: Environment
  readonly effective: Environment | LocalEnvironment
}

let host: LocalEnvironment | undefined

/** A simulation target without an image. Compare with `info.effectiveEnvironment === local()`. */
export function local(): LocalEnvironment {
  return host ??= Object.freeze({ name: "local" }) as LocalEnvironment
}

// Keep the same grammar and expanded repository length as environment.Spec.
// Strip only a final tag or digest, never the port on a registry.
function validImage(image: string) {
  if (typeof image !== "string" || image.length > 512) return false
  const path = image.replace(/(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|@sha256:[a-f0-9]{64})$/, "").split("/")
  const component = /^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$/
  let registry = "docker.io"
  if (path.length > 1 && (path[0] === "localhost" || /[.:]/.test(path[0]))) {
    registry = path.shift()!
    if (!/^[a-z0-9]+(?:(?:\.|-+)[a-z0-9]+)*(?::[0-9]+)?$/.test(registry)) return false
    if (registry === "index.docker.io") registry = "docker.io"
  }
  if (!path.every(part => component.test(part))) return false
  if (registry === "docker.io" && path.length === 1) path.unshift("library")
  return registry.length + 1 + path.join("/").length <= 255
}

// Validate once at declaration. A plain object (even one with a forged
// toJSON or pin) cannot be substituted for an immutable SDK value.
let declared: WeakSet<object> | undefined
export function isEnvironment(value: object): value is Environment {
  return declared?.has(value) === true
}

export function checkEnvironment(value: unknown): asserts value is Environment {
  if (!value || typeof value !== "object" || !isEnvironment(value)) {
    throw new TypeError("Expected a value created by environment()")
  }
}

/** Declare a reusable image for exec or an entire workspace. */
export function environment(name: string, options: EnvironmentOptions): Environment {
  if (typeof name !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$/.test(name)) {
    throw new TypeError("Invalid environment name")
  }
  if (!options || typeof options !== "object" || Array.isArray(options) ||
      Object.keys(options).some(key => key !== "image" && key !== "network")) {
    throw new TypeError("Expected environment options { image, network? }")
  }
  const { image, network = "none" } = options
  if (!validImage(image)) throw new TypeError(`Environment "${name}": expected an OCI image name, tag or sha256 digest`)
  if (network !== "none" && network !== "bridge") throw new TypeError(`Environment "${name}": expected network none or bridge`)
  const spec = { name, image, network }
  // Only Sobek's discovery VM collects declarations, before a run exists.
  const hooks = globalThis as { __nebulaEnvironment?: (spec: string) => void }
  hooks.__nebulaEnvironment?.(JSON.stringify(spec))
  const value = Object.freeze(Object.defineProperty(spec, "replaceWith", {
    value(effective: Environment | LocalEnvironment): EnvironmentOverride {
      if (effective !== local()) checkEnvironment(effective)
      return Object.freeze({ requested: value, effective })
    },
  })) as Environment
  declared ??= new WeakSet()
  declared.add(value)
  return value
}
