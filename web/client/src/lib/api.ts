// HTTP client for the ProxCloud API. Every response uses the platform envelope
// { data?, errors?: {code, message}, paging? } — this wrapper unwraps it and
// throws ApiError on errors so callers only ever see `data`.
import { config } from "./config"

export type Paging = { limit: number; offset: number; total: number }
export type Envelope<T> = {
  data?: T
  // details: optional machine-readable context some errors carry (e.g. the /init 409's {status, reason}).
  errors?: { code: number; message: string; details?: unknown }
  paging?: Paging
  redirectUrl?: string
}

export class ApiError extends Error {
  status: number
  code: number
  details?: unknown
  // The answer's headers, when it came from the API (the Retry-After of a 409).
  headers?: Headers
  constructor(status: number, code: number, message: string, details?: unknown, headers?: Headers) {
    // Never empty: pages show it, and an answer without a body has no text of its own (HTTP/2 has no status text).
    super(message || `HTTP ${status}`)
    this.status = status
    this.code = code
    this.details = details
    this.headers = headers
  }
}

let tokenProvider: () => string | undefined = () => undefined
export function setTokenProvider(fn: () => string | undefined) {
  tokenProvider = fn
}

// The API refuses a session that breaks an organization's SSO rules with a 403 whose message is an
// sso_* code. One place hears it, so no page has to.
let ssoRefusalHandler: (code: string) => void = () => undefined
export function setSsoRefusalHandler(fn: (code: string) => void) {
  ssoRefusalHandler = fn
}

// A 401 on a request that carried the session's token means the token is no longer accepted
// (expired, or revoked at the identity provider). The session is renewed once, with one renewal
// for all the requests that fail together, and the request is sent again with the new token.
// When it cannot be renewed the session is dropped, so the login page shows instead of a
// console in which every request fails.
export type SessionRecovery = {
  // Resolves to the new access token, or to undefined when the session cannot be renewed.
  renew: () => Promise<string | undefined>
  expire: () => void
}
let sessionRecovery: SessionRecovery | null = null
export function setSessionRecovery(recovery: SessionRecovery | null) {
  sessionRecovery = recovery
}

let renewing: Promise<string | undefined> | null = null
function renewSession(recovery: SessionRecovery): Promise<string | undefined> {
  renewing ??= recovery
    .renew()
    .catch(() => undefined)
    .finally(() => {
      renewing = null
    })
  return renewing
}

async function send(path: string, method: string, headers: Record<string, string>, body?: BodyInit): Promise<Response> {
  const request = (token?: string) =>
    fetch(`${config.apiUrl}${path}`, {
      method,
      headers: token ? { ...headers, Authorization: `Bearer ${token}` } : headers,
      body,
    })
  const token = tokenProvider()
  const resp = await request(token)
  const recovery = sessionRecovery
  if (resp.status !== 401 || !token || !recovery) return resp
  // Another request may have renewed the session while this one was in flight.
  const current = tokenProvider()
  const fresh = current && current !== token ? current : await renewSession(recovery)
  if (!fresh) {
    recovery.expire()
    return resp
  }
  // Sent once more only: a 401 on a fresh token is the API's answer, not a stale session.
  return request(fresh)
}

export type CloudScope = { serviceId: string; region: string }

export type ReqOpts = {
  method?: string
  body?: unknown
  rawBody?: BodyInit
  form?: Record<string, string>
  cloud?: CloudScope
  headers?: Record<string, string>
  // when true, return the raw Response (downloads)
  raw?: boolean
}

// Mock mode (frontend dev without a backend): src/mocks installs a handler at
// startup when VITE_MOCK=1 and every request short-circuits through it. The
// handler may throw ApiError to simulate failures.
export type MockHandler = (path: string, opts: ReqOpts) => Promise<Envelope<unknown>>
let mockHandler: MockHandler | null = null
export function setMockHandler(fn: MockHandler) {
  mockHandler = fn
}

export async function apiFetch<T = unknown>(path: string, opts: ReqOpts = {}): Promise<T> {
  const res = await apiFetchEnvelope<T>(path, opts)
  return res.data as T
}

export async function apiFetchEnvelope<T = unknown>(path: string, opts: ReqOpts = {}): Promise<Envelope<T>> {
  if (mockHandler) return (await mockHandler(path, opts)) as Envelope<T>
  const headers: Record<string, string> = { ...(opts.headers ?? {}) }
  if (opts.cloud) {
    headers["x-service-id"] = opts.cloud.serviceId
    headers["x-region-id"] = opts.cloud.region
  }

  let body: BodyInit | undefined
  if (opts.form) {
    body = new URLSearchParams(opts.form)
  } else if (opts.rawBody !== undefined) {
    body = opts.rawBody
  } else if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json"
    body = JSON.stringify(opts.body)
  }

  const resp = await send(path, opts.method ?? (body !== undefined ? "POST" : "GET"), headers, body)

  if (opts.raw) return { data: resp as unknown as T }

  const text = await resp.text()
  let env: Envelope<T> = {}
  try {
    env = text ? JSON.parse(text) : {}
  } catch {
    // non-envelope payload (raw endpoints like /account/details)
    if (!resp.ok) throw new ApiError(resp.status, resp.status, text || resp.statusText)
    return { data: undefined }
  }
  if (env.errors) {
    if (resp.status === 403 && env.errors.message?.startsWith("sso_")) ssoRefusalHandler(env.errors.message)
    throw new ApiError(resp.status, env.errors.code, env.errors.message, env.errors.details, resp.headers)
  }
  if (!resp.ok) throw new ApiError(resp.status, resp.status, resp.statusText, undefined, resp.headers)
  // raw (non-enveloped) JSON endpoints: treat the whole payload as data
  if (env.data === undefined && !("paging" in env)) return { data: env as unknown as T }
  return env
}

// Raw endpoints that return the object directly (no envelope), e.g. /account/details.
export async function apiFetchRaw<T = unknown>(path: string, opts: ReqOpts = {}): Promise<T> {
  if (mockHandler) return (await mockHandler(path, opts)).data as T
  const headers: Record<string, string> = { ...(opts.headers ?? {}) }
  let body: BodyInit | undefined
  if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json"
    body = JSON.stringify(opts.body)
  }
  const resp = await send(path, opts.method ?? (body !== undefined ? "POST" : "GET"), headers, body)
  if (!resp.ok) throw new ApiError(resp.status, resp.status, await resp.text())
  return (await resp.json()) as T
}
