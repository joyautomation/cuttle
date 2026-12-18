import { defineConfig } from '@playwright/test';
export default defineConfig({ testDir: 'e2e', use: { browserName: 'chromium', channel: process.env.CI ? undefined : 'chrome' }, reporter: 'list' });
