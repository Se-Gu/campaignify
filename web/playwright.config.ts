import { defineConfig, devices } from '@playwright/test'

// Runs inside the official Playwright image against the Compose stack
// (`make e2e`), so the base URL is the `web` service (by its alias), not localhost.
export default defineConfig({
  testDir: './e2e',
  // Keep artefacts out of the bind-mounted checkout when run in a container.
  outputDir: process.env.PW_OUTPUT_DIR ?? 'test-results',
  forbidOnly: true,
  retries: 0,
  // Web-first assertions wait up to 10 s; steps that need longer (the stream,
  // delivery) say so where they are asserted.
  expect: { timeout: 10_000 },
  reporter: 'list',
  use: {
    // Not http://web: Chromium preloads HSTS for that host (see docker-compose.test.yml).
    baseURL: process.env.E2E_BASE_URL ?? 'http://campaignify-web',
    trace: 'retain-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
})
