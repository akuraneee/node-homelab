import { defineConfig, devices } from '@playwright/test';

export default defineConfig({
  testDir: './tests',
  timeout: 30_000,
  use: {
    baseURL: process.env.NODE_E2E_URL ?? 'http://127.0.0.1:8080',
    launchOptions: process.env.NODE_CHROMIUM ? { executablePath: process.env.NODE_CHROMIUM } : {},
    trace: 'retain-on-failure'
  },
  projects: [
    { name: 'desktop', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } },
    { name: 'android', use: { ...devices['Pixel 7'] } }
  ]
});
