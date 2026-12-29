import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: '.',
  outputDir: (process.env.SHOTS ?? '/tmp') + '/failed',
  timeout: 80_000,
  workers: 3,
  fullyParallel: true,
  reporter: 'list',
  use: {
    baseURL: process.env.PANEL_URL ?? 'http://127.0.0.1:8080',
    channel: 'chrome',
    locale: 'tr-TR',
    timezoneId: 'Europe/Istanbul',
    screenshot: 'only-on-failure',
    launchOptions: { args: ['--autoplay-policy=no-user-gesture-required'] },
  },
  projects: [
    { name: 'setup', testMatch: 'setup.ts' },
    { name: 'panel', testMatch: '*.spec.ts', dependencies: ['setup'], use: { storageState: '/tmp/admin.json' } },
  ],
})
