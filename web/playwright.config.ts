import { defineConfig, devices } from '@playwright/test'

// Runs inside the official Playwright image against the Compose stack
// (`make e2e`), so the base URL is the `web` service, not localhost.
export default defineConfig({
  testDir: './e2e',
  // Keep artefacts out of the bind-mounted checkout when run in a container.
  outputDir: process.env.PW_OUTPUT_DIR ?? 'test-results',
  forbidOnly: true,
  retries: 0,
  reporter: 'list',
  use: {
    baseURL: process.env.E2E_BASE_URL ?? 'http://web',
    trace: 'retain-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
})
