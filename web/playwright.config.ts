import { defineConfig } from "@playwright/test";
const baseURL = "http://127.0.0.1:18691";
export default defineConfig({
  testDir: "tests",
  workers: 1,
  use: { baseURL, channel: process.env.BROWSER_CHANNEL },
  webServer: {
    command:
      'go run -exec "env HOME=$PWD/tests/home" ../cmd/evalboard serve --benchmarks ../benchmarks --demo --db :memory: --addr 127.0.0.1:18691',
    url: baseURL + "/api/health",
    reuseExistingServer: false,
  },
});
