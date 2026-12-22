// Request capture for specs against the mock app. The app calls src/mocks in-process, not over the network, so
// page.route sees nothing: recordCalls replaces the mock handler with one that records every call and passes it on
// to the fixture handlers. A "METHOD /path" key in overrides answers {data: value} instead; a key with the query string
// ("GET /path?a=1") wins over the one without, and a value {apiError: {status, message, details?}} fails the call with
// that ApiError. Install it after the first page load (main.tsx installs the mock then); earlier calls are not recorded.
import type { Page } from "@playwright/test"

export type MockCall = { method: string; path: string; body?: any; response?: any }

export async function recordCalls(page: Page, overrides: Record<string, unknown> = {}) {
  await page.evaluate(async (ov) => {
    const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts", setupPath = "/src/mocks/handlers/setup.ts"
    const { ApiError, setMockHandler } = await import(/* @vite-ignore */ apiPath)
    const { dispatch } = await import(/* @vite-ignore */ routerPath)
    // One-shot refusals and catalog flips: __oneShot / __flip set the shared counters the
    // mock's own handlers read (src/mocks/oneshot.ts, plain data — a closure would not
    // survive page.evaluate; the specifier is runtime-only so tsc does not resolve it).
    const oneShot: { n: number; flip: boolean; uploadRefuse?: number } | undefined = await import(/* @vite-ignore */ ("/src/mocks/" + "oneshot.ts")).then((m) => m.oneShot).catch(() => undefined)
    // Every recordCalls replaces the previous one's state, like its override map.
    if (oneShot) {
      oneShot.n = typeof ov["__oneShot"] === "number" ? (ov["__oneShot"] as number) : 0
      oneShot.flip = ov["__flip"] === true
      // __uploadRefuse arms the catalog-upload mock handler to refuse that many calls.
      if ("uploadRefuse" in oneShot) oneShot.uploadRefuse = typeof ov["__uploadRefuse"] === "number" ? (ov["__uploadRefuse"] as number) : 0
    }
    delete ov["__oneShot"]
    delete ov["__flip"]
    delete ov["__uploadRefuse"]
    // The signed-catalog mock keeps mutable state (the decisions, the serial reset); a spec
    // that overrides GET catalog needs its own data on the refetch after a decision too, so
    // the override object is handed to the mock's own handler, which serves it verbatim.
    // Some endpoints keep mutable state in the mock (the catalog decisions, the serial
    // reset, a template's publish gate); a spec that overrides one of them needs its data
    // to reach the mock's own handler, so the override map is set on every loaded copy of
    // the handler module (a page reload can leave a cache-busted ?t= copy in charge).
    const stateKeys = ["GET /admin/template-updates/catalog", "POST /admin/template-updates/templates/:id/publish", "GET /admin/template-updates/templates", "GET /admin/template-updates", "POST /admin/template-updates/publish-all"]
    const patches: Record<string, any> = {}
    for (const k of stateKeys) if (k in ov) patches[k] = ov[k]
    // The catalog override key may carry the ?refresh=1 query of the page's first read.
    const catalogKey = Object.keys(ov).find((k) => k.startsWith("GET /admin/template-updates/catalog"))
    if (catalogKey && !(catalogKey in patches)) patches[stateKeys[0]] = ov[catalogKey]
    // Same for an override whose key carries a query (the mock handler matches the bare path).
    for (const k of Object.keys(ov)) {
      if (!k.includes("?")) continue
      const bare = k.split("?")[0]
      if (!(bare in patches)) patches[bare] = ov[k]
    }
    {
      const mods: { mockCatalog?: { override?: unknown } }[] = []
      try { mods.push(await import(/* @vite-ignore */ setupPath)) } catch { /* */ }
      for (const url of performance.getEntriesByType("resource").map((e) => e.name)) {
        if (!url.includes("/src/mocks/handlers/setup.ts")) continue
        try { mods.push((await import(/* @vite-ignore */ url)) as never) } catch { /* not a module of this app */ }
      }
      for (const m of mods) if (m.mockCatalog) m.mockCatalog.override = { ...patches }
    }
    const w = window as unknown as { __calls: unknown[] }
    w.__calls = []
    setMockHandler((path: string, opts: { method?: string; body?: unknown }) => {
      const method = (opts.method ?? (opts.body !== undefined ? "POST" : "GET")).toUpperCase()
      const rec: MockCall = { method, path, body: opts.body }
      w.__calls.push(rec)
      const key = `${method} ${path}` in ov ? `${method} ${path}` : `${method} ${path.split("?")[0]}`
      if (!(key in ov)) {
        // Keep the answered envelope: a spec can assert on what a GET returned.
        const p = dispatch(path, opts)
        p.then((env: any) => { rec.response = env?.data }, () => { rec.response = undefined })
        return p
      }
      const fail = (ov[key] as { apiError?: { status: number; message: string; details?: Record<string, unknown> } } | null)?.apiError
      if (fail) return Promise.reject(new ApiError(fail.status, fail.status, fail.message, fail.details))
      rec.response = ov[key]
      return Promise.resolve({ data: ov[key] })
    })
  }, overrides)
}

// calls lists the recorded calls of a method whose path (with its query string) matches.
export async function calls(page: Page, method: string, path: string | RegExp): Promise<MockCall[]> {
  const all = await page.evaluate(() => (window as unknown as { __calls: MockCall[] }).__calls)
  return all.filter((c) => c.method === method && (typeof path === "string" ? c.path.split("?")[0] === path : path.test(c.path)))
}

// navigate changes the route inside the app, so recorded overrides stay installed (a page.goto reloads the mock).
export async function navigate(page: Page, url: string) {
  await page.evaluate((u) => {
    history.pushState({}, "", u)
    dispatchEvent(new PopStateEvent("popstate"))
  }, url)
}
