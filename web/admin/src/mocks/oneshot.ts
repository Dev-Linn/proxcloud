// Plain mutable counters shared by the specs and the mock handler module (same mechanism as
// mockCatalog.override): let a spec refuse a call once, or flip a fixture between reads —
// page.evaluate cannot carry closures. Reset per spec through recordCalls (its overrides).
export const oneShot = { n: 0, flip: false, uploadRefuse: 0 }
