declare const reference: unique symbol
/** An opaque reference to an operator-provided secret. */
export type Secret = { readonly [reference]: "secret" }
/** A resource reference retaining its versioned type, e.g. Resource<"oci.registry/v1">. */
export type Resource<T extends string = string> = { readonly [reference]: { readonly type: T } }

export type FileBindings = {
  /** Map environment variable names to secrets. The process receives file paths. */
  secretFiles?: Readonly<Record<string, Secret>>
  /** Map environment variable names to versioned resources, also supplied as files. */
  resourceFiles?: Readonly<Record<string, Resource>>
}

type Declaration = { readonly name: string, readonly type?: string }
export type BindingRequest = Declaration & { readonly env: string }

// References have no public data or provider state. Only the scheduling
// adapter and the simulator can look up an SDK declaration by identity.
let declared: WeakMap<object, Declaration> | undefined
export function bindingOf(value: Secret | Resource) {
  return declared?.get(value)
}

function asData(): never {
  throw new TypeError("Secret and resource references cannot be serialized as data; use secretFiles or resourceFiles")
}

function declare(binding: Declaration) {
  if (typeof binding.name !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(binding.name)) {
    throw new TypeError("Invalid secret or resource name")
  }
  const value = Object.freeze(Object.defineProperties({}, {
    toJSON: { value: asData },
    [Symbol.toPrimitive]: { value: asData },
  }))
  declared ??= new WeakMap()
  declared.set(value, binding)
  return value
}

/** Request a logical secret by name, never by value. */
export function secret(name: string): Secret {
  return declare({ name }) as Secret
}

/** Request a logical resource with an exact type, e.g. "oci.registry/v1". */
export function resource<T extends string>(name: string, type: T): Resource<T> {
  if (typeof type !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}\/v[1-9][0-9]{0,5}$/.test(type)) {
    throw new TypeError("Expected a versioned resource type, e.g. oci.registry/v1")
  }
  return declare({ name, type }) as Resource<T>
}

// Validate and capture once, before a lazy task or reusable handler can
// outlive its options. Match internal/binding's wire grammar and byte order.
export function fileRequests(options: FileBindings, env?: Readonly<Record<string, string>>) {
  if ("bindings" in options) throw new TypeError("Use secretFiles or resourceFiles instead of raw bindings")
  if (options.secretFiles === undefined && options.resourceFiles === undefined) return
  const requests: BindingRequest[] = []
  for (const key of ["secretFiles", "resourceFiles"] as const) {
    const files = options[key]
    if (files === undefined) continue
    if (!files || typeof files !== "object" || declared?.has(files) ||
        (Object.getPrototypeOf(files) !== Object.prototype && Object.getPrototypeOf(files) !== null)) {
      throw new TypeError(`Expected ${key} to map environment names to references`)
    }
    const names = Object.keys(files)
    if (requests.length + names.length > 16) throw new RangeError("Expected at most 16 binding requests")
    for (const name of names) {
      if (!/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(name)) throw new TypeError(`Invalid ${key} environment name`)
      if (/^(PATH|HOME|TMPDIR|TRACEPARENT|NEBULA_IDEMPOTENCY_KEY)$/i.test(name)) {
        throw new TypeError(`Reserved binding environment name "${name}"`)
      }
      if (env && Object.prototype.hasOwnProperty.call(env, name) || requests.some(r => r.env === name)) {
        throw new TypeError(`Conflicting environment variable "${name}" in env, secretFiles or resourceFiles`)
      }
      const binding = bindingOf(files[name])
      if (!binding || (binding.type === undefined) !== (key === "secretFiles")) {
        throw new TypeError(`Expected ${key}.${name} to be created by ${key === "secretFiles" ? "secret" : "resource"}()`)
      }
      if (requests.some(r => r.name === binding.name && r.type !== binding.type)) {
        throw new TypeError(`Conflicting types for binding "${binding.name}"`)
      }
      requests.push({ env: name, ...binding })
    }
  }
  if (requests.length) return requests.sort((a, b) => a.env < b.env ? -1 : a.env > b.env ? 1 : 0)
}
