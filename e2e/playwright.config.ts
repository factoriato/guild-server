import { defineConfig, devices } from "@playwright/test";

// The suite runs against a fresh Compose stack (deploy/compose) started with
// GUILD_SETUP_TOKEN=$E2E_SETUP_TOKEN. Files run in order: journeys first,
// then accessibility and layout checks with the same account.
export default defineConfig({
  testDir: "tests",
  fullyParallel: false,
  workers: 1,
  timeout: 90_000,
  expect: { timeout: 15_000 },
  retries: 0,
  reporter: [["list"], ["html", { open: "never", outputFolder: "playwright-report" }]],
  use: {
    baseURL: process.env.E2E_BASE_URL ?? "http://localhost:8700",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
