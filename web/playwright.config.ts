import { defineConfig, devices } from '@playwright/test'

// The end-to-end seam exists to prove one thing item 1 cannot yet prove and
// later items must never lose: the app boots and runs with no backend, no CLI,
// and no API origin reachable.
export default defineConfig({
  testDir: './e2e',
  // The live tier is opt-in and skips loudly when its relay is absent, so a
  // missing relay is never reported as a pass.
  testIgnore: process.env['MANIFEST_WEB_E2E_LIVE'] === '1' ? [] : ['**/live-relay.spec.ts'],
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [['github'], ['html', { open: 'never' }]] : [['list']],
  use: {
    baseURL: 'http://127.0.0.1:4173',
    trace: 'on-first-retry',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: 'pnpm exec vite preview --host 127.0.0.1 --port 4173 --strictPort',
    url: 'http://127.0.0.1:4173',
    reuseExistingServer: !process.env.CI,
  },
})
