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
    { name: 'mobile-chromium', testMatch: /browser\/mobile-(?:workspace|reading|outline|continuous-reading)\.spec\.ts/, use: chromiumUse },
    { name: 'mobile-webkit', testMatch: /browser\/mobile-(?:workspace|reading|outline|continuous-reading)\.spec\.ts/, use: { ...devices['iPhone 13'] } },
  ],
})
