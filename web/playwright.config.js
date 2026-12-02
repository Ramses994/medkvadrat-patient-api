import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: '.',
  testMatch: ['dashboard_live.spec.js', 'dashboard_staff.spec.js', 'dashboard_pilot.spec.js'],
  timeout: 30000,
  workers: 1,
  use: {
    headless: true,
    ...(process.env.CI ? {} : { channel: 'chrome' }),
    viewport: { width: 1100, height: 560 },
  },
});
