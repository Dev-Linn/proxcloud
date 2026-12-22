import { defineConfig } from "@playwright/test"

// The set CI runs (spa-smoke). Against the production build (`npm run build` first), but for the walks through a page
// that need the mock API: a production build never contains it, so *.mock.spec.ts runs against the mock dev server.
const build = "http://localhost:4174", mock = "http://localhost:4274"

export default defineConfig({
  testDir: "./e2e-smoke",
  timeout: 30_000,
  reporter: [["list"]],
  projects: [
    { name: "build", testIgnore: "*.mock.spec.ts", use: { baseURL: build } },
    { name: "mock", testMatch: "*.mock.spec.ts", use: { baseURL: mock, viewport: { width: 1280, height: 800 } } },
  ],
  webServer: [
    { command: "npm run preview -- --port 4174 --strictPort", url: build, timeout: 30_000 },
    { command: "npm run dev:mock -- --port 4274 --strictPort", url: mock, timeout: 30_000 },
  ],
})
