import { setTimeout as sleep } from "node:timers/promises"

type AnyEvents = Record<string, unknown>

/**
 * A stable nonblank ID (up to 256 UTF-8 bytes) within one source, with JSON
 * data selected by the event type. The entire envelope must fit in 1 MiB.
 */
export type SourceEvent<Events extends object = AnyEvents> = {
  [K in keyof Events & string]: { readonly id: string, readonly type: K, readonly data: Events[K] }
}[keyof Events & string]

/** Both outcomes confirm durable ingestion, independent of downstream runs. */
export type Receipt = {
  readonly receiptId: string
  readonly status: "accepted" | "duplicate"
}

/** Cancel the whole operation, including any retry delays. */
export type EmitOptions = { signal?: AbortSignal }

/** Pass this function directly to a producer; it does not depend on `this`. */
export type Emit<Events extends object = AnyEvents> =
  (event: SourceEvent<Events>, options?: EmitOptions) => Promise<Receipt>

export type Connector<Events extends object = AnyEvents> = { readonly emit: Emit<Events> }

export type ConnectorOptions = {
  /** Full /v1/sources/{sourceId}/events endpoint. HTTP is allowed only on loopback. */
  url: string | URL
  /** Write-only source credential, without the Bearer prefix. */
  token: string
  /** Total attempts including the first (1–10, default 3). */
  maxAttempts?: number
  /** Per-attempt timeout including reading the receipt (default 10 seconds). */
  timeoutMs?: number
  /** A fetch-compatible transport. Must honor redirect and signal. */
  fetch?: (url: string, init: RequestInit) => Promise<Response>
}

export type ConnectorErrorCode =
  | "invalid_config" | "invalid_event" | "http" | "invalid_receipt" | "network" | "timeout" | "aborted"

/** Failures never include credentials, event data, response bodies or transport errors. */
export class ConnectorError extends Error {
  readonly code: ConnectorErrorCode
  /** Whether resending the identical event later could succeed. */
  readonly retryable: boolean
  /** HTTP status when a response was received. */
  readonly status?: number
  /** Server-requested delay, including delays too long for automatic retries. */
  readonly retryAfterMs?: number

  constructor(code: ConnectorErrorCode, message: string, status?: number, retryAfterMs?: number) {
    super(message)
    this.name = "ConnectorError"
    this.code = code
    this.status = status
    this.retryable = code === "network" || code === "timeout" || status === 408 || status === 429 ||
      (status !== undefined && status >= 500 && status < 600)
    if (this.retryable) this.retryAfterMs = retryAfterMs
  }
}

function endpoint(value: string | URL) {
  const url = URL.parse(value)
  if (!url || url.username || url.password || url.search || url.hash ||
    !/^\/v1\/sources\/[^/]+\/events$/.test(url.pathname) || /%2f|%5c/i.test(url.pathname)) {
    throw new ConnectorError("invalid_config", "Expected a full /v1/sources/{sourceId}/events URL")
  }
  const host = url.hostname
  const loopback = host === "localhost" || host === "[::1]" || /^127\.\d+\.\d+\.\d+$/.test(host)
  if (url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) {
    throw new ConnectorError("invalid_config", "Source URL must use HTTPS except on loopback")
  }
  return url.href
}

// Go's strings.TrimSpace also treats NEXT LINE (U+0085) as whitespace.
function validId(value: unknown): value is string {
  return typeof value === "string" && value.isWellFormed() && /[^\s\u0085]/.test(value)
}

// Serialize data separately: JSON.stringify({data: undefined}) silently drops
// a required field, including when a custom toJSON returns undefined.
function encode(event: SourceEvent) {
  const { id, type } = event ?? {}
  if (!validId(id) || Buffer.byteLength(id) > 256) {
    throw new ConnectorError("invalid_event", "Expected a nonblank ID of at most 256 UTF-8 bytes")
  }
  if (typeof type !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$/.test(type)) {
    throw new ConnectorError("invalid_event", "Invalid event type")
  }
  let json: string | undefined
  try {
    json = JSON.stringify(event.data)
  } catch {
    // Do not surface exceptions from user-defined serializers.
  }
  if (json === undefined) throw new ConnectorError("invalid_event", "Expected JSON event data")
  const body = `{"id":${JSON.stringify(id)},"type":"${type}","data":${json}}`
  if (Buffer.byteLength(body) > 1024 * 1024) {
    throw new ConnectorError("invalid_event", "Event exceeds 1 MiB")
  }
  return body
}

function retryAfter(value: string | null) {
  if (!value) return
  if (/^\d+$/.test(value)) return Math.min(Number.MAX_SAFE_INTEGER, Number(value) * 1000)
  // Date.parse also accepts numbers and partial dates that aren't HTTP dates.
  if (/^[A-Za-z]{3}, /.test(value)) {
    const at = Date.parse(value)
    if (Number.isFinite(at)) return Math.max(0, at - Date.now())
  }
}

function httpError(status: number, retryAfterMs?: number) {
  return new ConnectorError("http", `Source returned HTTP ${status}`, status, retryAfterMs)
}

const utf8 = new TextDecoder("utf-8", { fatal: true })
const maxReceiptBytes = 4096

async function receipt(response: Response): Promise<Receipt | ConnectorError> {
  if (response.status !== 202 || response.redirected) {
    void response.body?.cancel().catch(() => {})
    return httpError(response.status, retryAfter(response.headers.get("Retry-After")))
  }
  // A broken stream is a lost response. A complete but malformed response
  // is a protocol error and must never be treated as an acknowledgement.
  const invalid = () => new ConnectorError("invalid_receipt", "Invalid source receipt", 202)
  if (!response.body) return invalid()
  const reader = response.body.getReader()
  const chunks: Uint8Array[] = []
  let bytes = 0
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    bytes += value.byteLength
    if (bytes > maxReceiptBytes) {
      void reader.cancel().catch(() => {})
      return invalid()
    }
    if (value.byteLength) chunks.push(value)
  }
  try {
    const { receiptId, status } = JSON.parse(utf8.decode(chunks.length === 1 ? chunks[0] : Buffer.concat(chunks)))
    if (validId(receiptId) && (status === "accepted" || status === "duplicate")) {
      return { receiptId, status }
    }
  } catch {
    // JSON parser diagnostics can include the response body.
  }
  return invalid()
}

function aborted() {
  return new ConnectorError("aborted", "Source request aborted")
}

// Race the entire operation, not just receipt of the response headers. Signal
// the transport as well so it can release its socket on timeout or cancellation.
async function attempt(
  send: (signal: AbortSignal) => Promise<Receipt | ConnectorError>, timeoutMs: number, signal?: AbortSignal,
) {
  if (signal?.aborted) throw aborted()
  const controller = new AbortController()
  const canceled = Promise.withResolvers<never>()
  function cancel() {
    canceled.reject()
    controller.abort()
  }
  const timer = setTimeout(cancel, timeoutMs)
  signal?.addEventListener("abort", cancel, { once: true })
  try {
    return await Promise.race([send(controller.signal), canceled.promise])
  } catch {
    if (signal?.aborted) throw aborted()
    if (controller.signal.aborted) return new ConnectorError("timeout", "Source request timed out")
    return new ConnectorError("network", "Source request failed")
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener("abort", cancel)
  }
}

/**
 * Publish to one source. Acknowledge upstream only after `emit` resolves;
 * on an uncertain outcome resend the same ID and content. Network failures,
 * timeouts, 408, 429 and 5xx retry with backoff. Retry-After over 30 seconds
 * is surfaced immediately so the producer can apply upstream flow control.
 * Inspect `ConnectorError.status` for 400 (bad envelope), 409 (ID conflict)
 * or 422 (rejected data).
 */
export function connect<Events extends object = AnyEvents>({
  url, token, maxAttempts = 3, timeoutMs = 10_000, fetch: transport = globalThis.fetch,
}: ConnectorOptions): Connector<Events> {
  const target = endpoint(url)
  if (typeof token !== "string" || !/^[a-zA-Z0-9._~+/-]+=*$/.test(token)) {
    throw new ConnectorError("invalid_config", "Expected a source bearer token")
  }
  if (!Number.isInteger(maxAttempts) || maxAttempts < 1 || maxAttempts > 10) {
    throw new ConnectorError("invalid_config", "Expected maxAttempts from 1 to 10")
  }
  if (!Number.isInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 2_147_483_647) {
    throw new ConnectorError("invalid_config", "Expected a positive timeout in milliseconds up to 2147483647")
  }
  return {
    async emit(event, { signal } = {}) {
      if (signal?.aborted) throw aborted()
      const body = encode(event)
      async function send(signal: AbortSignal) {
        return receipt(await transport(target, {
          method: "POST", redirect: "manual", credentials: "omit", signal, body,
          headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
        }))
      }
      for (let n = 1; ; n++) {
        const result = await attempt(send, timeoutMs, signal)
        if (!(result instanceof ConnectorError)) return result
        if (!result.retryable || n >= maxAttempts) throw result
        const delay = result.retryAfterMs ?? Math.min(5000, 100 * 2 ** (n - 1)) * (0.5 + Math.random() / 2)
        if (delay > 30_000) throw result
        try {
          await sleep(delay, undefined, { signal })
        } catch {
          throw aborted()
        }
      }
    },
  }
}

/**
 * In-memory source for producer tests. Pass `fake.emit` in place of `client.emit`.
 * `events` contains JSON snapshots in first-acceptance order. Identical retries
 * return the original receipt; reusing an ID with different bytes fails with 409.
 */
export function fakeConnector<Events extends object = AnyEvents>():
  Connector<Events> & { readonly events: readonly SourceEvent<Events>[] } {
  const records = new Map<string, { body: string, receiptId: string }>()
  const events: SourceEvent<Events>[] = []
  return {
    events,
    async emit(event, { signal } = {}) {
      if (signal?.aborted) throw aborted()
      const body = encode(event)
      const snapshot: SourceEvent<Events> = JSON.parse(body)
      const prior = records.get(snapshot.id)
      if (prior) {
        if (prior.body !== body) throw httpError(409)
        return { receiptId: prior.receiptId, status: "duplicate" }
      }
      const receiptId = `fake-${records.size + 1}`
      records.set(snapshot.id, { body, receiptId })
      events.push(snapshot)
      return { receiptId, status: "accepted" }
    },
  }
}
