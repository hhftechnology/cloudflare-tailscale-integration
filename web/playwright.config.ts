import { defineConfig } from "@playwright/test";

const url = new URL(process.env.E2E_BASE_URL ?? "http://127.0.0.1:8080");
if (!["127.0.0.1", "localhost", "[::1]"].includes(url.hostname))
  throw new Error("Forward the disposable manager to loopback first.");

export default defineConfig({
  testDir: "tests",
  testMatch: "**/*.e2e.ts",
  workers: 1,
  timeout: 90000,
  use: {
    baseURL: url.origin,
    channel: process.env.CTI_CHROME_PATH ? undefined : "chrome",
    launchOptions: {
      executablePath: process.env.CTI_CHROME_PATH,
      chromiumSandbox: true,
    },
    serviceWorkers: "block",
    viewport: { width: 1366, height: 850 },
    trace: "off",
    video: "off",
    screenshot: "off",
  },
});
