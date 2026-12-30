import { defineConfig, devices } from '@playwright/test'
import base from './playwright.config'

// Optional touch-browser coverage; install Chromium and WebKit before running.
const chromiumExecutable = process.env.DENOVA_PW_CHROMIUM_EXECUTABLE
const chromiumUse = {
  ...devices['Pixel 5'],
  ...(chromiumExecutable ? { launchOptions: { executablePath: chromiumExecutable } } : {}),
}

export default defineConfig({
  ...base,
  projects: [
    { name: 'mobile-chromium', testMatch: /e2e\/mobile\.spec\.ts/, use: { ...devices['Pixel 5'] } },
    { name: 'mobile-webkit', testMatch: /e2e\/mobile\.spec\.ts/, use: { ...devices['iPhone 13'] } },
    { name: 'mobile-browser-chromium', testMatch: /browser\/mobile-(?:workspace|reading|outline|continuous-reading)\.spec\.ts/, use: chromiumUse },
    { name: 'mobile-browser-webkit', testMatch: /browser\/mobile-(?:workspace|reading|outline|continuous-reading)\.spec\.ts/, use: { ...devices['iPhone 13'] } },
  ],
})
