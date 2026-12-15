import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import {
  writable,
  type Session,
  type State,
  type UpdateStatus,
} from "../src/api";

const hostname = process.env.E2E_NODE_HOSTNAME ?? "studio";
const target = process.env.E2E_TARGET ?? "http://hello:8080";
const port = process.env.E2E_PORT ?? "8080";
const key = process.env.E2E_AUTH_KEY;
const token = process.env.E2E_SETUP_TOKEN;
const password = process.env.E2E_PASSWORD ?? "";

test.beforeEach(async ({ page, baseURL }) => {
  if (!token || !password)
    throw new Error(
      "Set E2E_SETUP_TOKEN and E2E_PASSWORD for a clean disposable installation.",
    );
  await page.route("**/*", (route) =>
    new URL(route.request().url()).origin === baseURL
      ? route.continue()
      : route.abort(),
  );
});

function controls(page: Page) {
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  const link = (name: string) => page.getByRole("link", { name, exact: true });
  const fill = (name: string, value: string) =>
    page.getByLabel(name, { exact: true }).fill(value);
  return { button, fill, link };
}
async function login(page: Page, name = "owner") {
  const { button, fill, link } = controls(page);
  await page.goto("/");
  await fill("Username", name);
  await fill("Password", password);
  await button("Sign in").click();
  await link("Services").click();
  await expect(
    page.getByRole("heading", { name: "Services", exact: true }),
  ).toBeVisible();
  return { button, fill, link };
}
async function logout(page: Page) {
  const { button } = controls(page);
  await page.getByRole("button", { name: /Account/ }).click();
  await button("Sign out").click();
  await expect(button("Sign in")).toBeVisible();
  expect((await page.request.get("/api/v1/state")).status()).toBe(401);
}
async function state(page: Page): Promise<State> {
  const response = await page.request.get("/api/v1/state");
  expect(response.ok()).toBeTruthy();
  return response.json();
}
async function post(page: Page, path: string, data: object) {
  const session: Session = await (
    await page.request.get("/api/v1/session")
  ).json();
  if (!session.csrf) throw new Error("Expected a signed-in session");
  return page.request.post("/api/v1/" + path, {
    data,
    headers: { "X-CSRF-Token": session.csrf },
  });
}

async function reviewAndApply(page: Page, expected: "success" | "partial") {
  const { button } = controls(page);
  const previous = (await state(page)).operations[0]?.id;
  await button("Review changes").click();
  await button("Apply changes").click();
  await expect(
    page.getByRole("heading", { name: "Operations", exact: true }),
  ).toBeVisible();
  await expect
    .poll(
      async () => {
        const op = (await state(page)).operations[0];
        return op?.id === previous ? undefined : op?.status;
      },
      { timeout: 30000 },
    )
    .toBe(expected);
  await expect(
    page
      .getByRole("article")
      .first()
      .getByText(expected === "success" ? "Success" : "Partial", {
        exact: true,
      })
      .first(),
  ).toBeVisible({ timeout: 12000 });
}

// One disposable installation, fresh browser context and sign-in per workflow.
test("local setup, draft, review, apply and user provisioning", async ({
  page,
}) => {
  const { button, fill, link } = controls(page);
  if (!token) throw new Error("Missing setup token");
  await page.goto("/");
  await expect(
    page.getByRole("heading", { name: "Create the first admin" }),
  ).toBeVisible();
  await fill("Username", "owner");
  await fill("Password", password);
  await fill("Setup token", token);
  await button("Create admin").click();
  await link("Services").click();
  await button("Add service").click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await button("Add service").click();
  await fill("Service name", "Studio library");
  await fill("Destination", target);
  await page
    .getByRole("checkbox", { name: "Add a private Tailscale route" })
    .click();
  await fill("Identity name", "Studio");
  await fill("Node hostname", hostname);
  await fill("Private TCP port", port);
  if (key) await fill("Tailscale auth key", key);
  else
    await page
      .getByRole("checkbox", { name: "Enable connector on apply" })
      .click();
  await button("Save draft").click();
  await button("View active").click();
  await expect(page.getByText("No services yet")).toBeVisible();
  await button("Edit draft").click();
  await button("Review changes").click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText(target);
  await expect(dialog).toContainText(hostname + ":" + port);
  await button("Cancel").click();
  await expect(
    page.getByText("Saved edits stay inactive until applied."),
  ).toBeVisible();
  await button("Review changes").click();
  await button("Apply changes").click();
  await expect(
    page.getByRole("heading", { name: "Operations", exact: true }),
  ).toBeVisible();
  await expect(page.getByText("Success", { exact: true }).first()).toBeVisible({
    timeout: 30000,
  });
  await link("Services").click();
  await expect(
    page.getByText(hostname + ":" + port, { exact: true }),
  ).toBeVisible();
  await expect(button("Review changes")).toHaveCount(0);
  await page.reload();
  await expect(page.getByText(target, { exact: true })).toBeVisible();
  await expect(
    page.getByText("1 service · 1 route · 1 connector"),
  ).toBeVisible();
  const audit = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa"])
    .analyze();
  expect(audit.violations).toEqual([]);
  await page.setViewportSize({ width: 320, height: 700 });
  await expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth))
    .toBeLessThanOrEqual(320);
  await page.getByRole("button", { name: /Light (mode|theme)/ }).click();
  await expect(page.locator("html")).not.toHaveClass(/dark/);
  await page.getByRole("button", { name: /Dark (mode|theme)/ }).click();
  await page.setViewportSize({ width: 1280, height: 800 });
  await link("Users").click();
  for (const name of ["viewer", "operator"]) {
    await button("Add user").click();
    await fill("Username", name);
    await fill("Password", password);
    if (name === "operator") {
      await dialog.getByRole("combobox").click();
      await page.getByRole("option", { name: "Operator", exact: true }).click();
    }
    await button("Create user").click();
    await expect(
      page.getByRole("heading", { name, exact: true }),
    ).toBeVisible();
  }
  await logout(page);
});

test("viewer can read logs, cannot write and loses access on logout", async ({
  page,
}) => {
  const { button, link } = await login(page, "viewer");
  await expect(button("Add route")).toHaveCount(0);
  await expect(link("Users")).toHaveCount(0);
  await link("Connectors").click();
  await expect(button("Logs")).toBeVisible();
  await expect(button("Restart")).toHaveCount(0);
  await button("Logs").click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await link("Settings").click();
  await expect(page.getByRole("heading", { name: "Updates" })).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Account audit history" }),
  ).toHaveCount(0);
  expect((await page.request.get("/api/v1/audit")).status()).toBe(403);
  const before = await state(page);
  expect((await post(page, "draft", writable(before))).status()).toBe(403);
  expect((await page.request.get("/api/v1/users")).status()).toBe(403);
  expect((await state(page)).draft).toBeUndefined();
  await logout(page);
});

test("operator can discard a changed private port but cannot change the destination", async ({
  page,
}) => {
  const { button, fill, link } = await login(page, "operator");
  await expect(button("Add route")).toBeVisible();
  await expect(button("Add service")).toHaveCount(0);
  const before = await state(page);
  const newPort = port === "9090" ? "9091" : "9090";
  await button("Edit route " + hostname + ":" + port).click();
  await fill("Private TCP port", newPort);
  await button("Save draft").click();
  await expect(
    page.getByText(hostname + ":" + newPort, { exact: true }),
  ).toBeVisible();
  await page.reload();
  await button("View active").click();
  await expect(
    page.getByText(hostname + ":" + port, { exact: true }),
  ).toBeVisible();
  await button("Discard").click();
  await button("Discard draft").click();
  await expect(button("Review changes")).toHaveCount(0);
  const after = await state(page);
  expect(after.draft).toBeUndefined();
  expect(after.version).toBe(before.version);
  expect(after.routes).toEqual(before.routes);
  const denied = writable(before);
  denied.services[0] = {
    ...denied.services[0]!,
    target: "http://otherapp:8081",
  };
  expect((await post(page, "draft", denied)).status()).toBe(403);
  await link("Connectors").click();
  await expect(button("Restart")).toBeVisible();
  await expect(button("Stop")).toHaveCount(0);
  await logout(page);
});

test("an account edit revokes a second browser session", async ({
  page,
  browser,
  baseURL,
}) => {
  const { button, link } = await login(page);
  await link("Users").click();
  const other = await browser.newContext({ baseURL, serviceWorkers: "block" });
  try {
    await other.route("**/*", (route) =>
      new URL(route.request().url()).origin === baseURL
        ? route.continue()
        : route.abort(),
    );
    const viewer = await other.newPage();
    const controls = await login(viewer, "viewer");
    await page
      .getByRole("listitem")
      .filter({
        has: page.getByRole("heading", { name: "viewer", exact: true }),
      })
      .getByRole("button", { name: "Edit user" })
      .click();
    await button("Update user").click();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await controls.button("Refresh state").click();
    await expect(controls.button("Sign in")).toBeVisible();
    await expect(controls.link("Services")).toHaveCount(0);
  } finally {
    await other.close();
  }
  await logout(page);
});

test("configured services share private identities and stay searchable on mobile", async ({
  page,
}) => {
  const { button, link } = await login(page);
  const config = writable(await state(page));
  // These local fixtures are saved, reviewed and applied by the real manager.
  // Disabled identities ensure the targets never receive traffic.
  config.connectors.push(
    {
      id: "home",
      name: "Home",
      hostname: "home",
      kind: "tailscale",
      enabled: false,
    },
    {
      id: "office",
      name: "Office",
      hostname: "office",
      kind: "tailscale",
      enabled: false,
    },
  );
  for (const [serviceId, name, port, connectorIds] of [
    ["grafana", "Grafana", 3000, ["office"]],
    ["photos", "Photos", 2283, ["home", "office"]],
    ["media", "Media", 8096, ["home"]],
  ] as const) {
    config.services.push({
      id: serviceId,
      name,
      target: "http://" + serviceId + ":" + port,
    });
    for (const connectorId of connectorIds)
      config.routes.push({
        id: connectorId + "-" + serviceId,
        connectorId,
        serviceId,
        port,
      });
  }
  expect((await post(page, "draft", config)).ok()).toBeTruthy();
  await page.reload();
  await reviewAndApply(page, "success");
  await link("Services").click();
  await page.reload();
  await expect(
    page.getByText("4 services · 5 routes · 3 connectors"),
  ).toBeVisible();
  await expect(page.getByText("Stopped", { exact: true })).toHaveCount(
    key ? 4 : 5,
  );
  await expect(page.getByRole("article")).toHaveCount(4);
  await page.evaluate(() => document.fonts.ready);
  const search = page.getByRole("searchbox", { name: "Search services" });
  const searchRect = await search.boundingBox();
  const addRect = await button("Add service").boundingBox();
  expect(Math.abs(searchRect!.y - addRect!.y)).toBeLessThan(8);
  await page.screenshot({ path: "test-results/services.png", fullPage: true });
  await link("Dashboard").click();
  await expect(
    page.getByRole("heading", { name: "Connection health" }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Project", exact: true })
      .getByRole("link", { name: "Source on GitHub" }),
  ).toHaveAttribute(
    "href",
    "https://github.com/hhftechnology/cloudflare-tailscale-integration",
  );
  await expect(
    page.getByRole("region", { name: "Project", exact: true }),
  ).toContainText(
    process.env.CTI_EXPECT_VERSION || /^.*v\d+\.\d+\.\d+(?:-dev)?/s,
  );
  await button("Collapse").click();
  await button("Expand").click();
  await page.setViewportSize({ width: 1440, height: 1200 });
  await page.screenshot({ path: "test-results/dashboard.png", fullPage: true });
  expect(
    (
      await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa"])
        .analyze()
    ).violations,
  ).toEqual([]);
  await page.setViewportSize({ width: 320, height: 740 });
  await expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth))
    .toBeLessThanOrEqual(320);
  await button("Explore Routes").click();
  await search.fill("office:2283");
  await expect(page.getByRole("article")).toHaveCount(1);
  await expect(
    page.getByRole("heading", { name: "Photos", exact: true }),
  ).toBeVisible();
  await search.clear();
  await expect(page.getByRole("article")).toHaveCount(4);
  await expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth))
    .toBeLessThanOrEqual(320);
  await page.getByRole("button", { name: /Light (mode|theme)/ }).click();
  await button("Edit route home:2283").click();
  await expect(
    page.getByLabel("Private TCP port", { exact: true }),
  ).toHaveValue("2283");
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeInViewport();
  await expect
    .poll(() => dialog.evaluate((el) => el.scrollWidth <= el.clientWidth))
    .toBe(true);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await page.getByRole("button", { name: /Dark (mode|theme)/ }).click();
  await logout(page);
});

test("blocks a missing key and preserves successful results when the optional agent is absent", async ({
  page,
}) => {
  const { button, fill, link } = await login(page);
  await link("Connectors").click();
  await button("Add connector").click();
  await fill("Connector name", "Unenrolled");
  await fill("Node hostname", "missing-key");
  await button("Save draft").click();
  await expect(
    page.getByText(/needs a Tailscale enrollment key/),
  ).toBeVisible();
  expect((await state(page)).draft).toBeUndefined();
  await page.keyboard.press("Escape");
  // This fixture has no Docker socket or worker agent. No enrollment leaves it.
  const config = writable(await state(page));
  config.connectors.push({
    id: "agent-test",
    name: "Unenrolled",
    hostname: "missing-agent",
    kind: "advanced",
    enabled: true,
    authKey: "synthetic",
  });
  config.routes.push({
    id: "advanced-fixture-route",
    connectorId: "agent-test",
    serviceId: config.services[0]!.id,
    port: 8080,
  });
  expect((await post(page, "draft", config)).ok()).toBeTruthy();
  await button("Refresh state").click();
  await reviewAndApply(page, "partial");
  await button("View connector logs").click();
  const diagnostic = page.getByRole("dialog");
  await expect(
    diagnostic.getByRole("heading", { name: "Last error" }),
  ).toBeVisible();
  await expect(
    diagnostic.getByRole("heading", { name: "Selected route" }),
  ).toBeVisible();
  await expect(diagnostic.getByText("Worker health unavailable")).toBeVisible();
  await diagnostic.screenshot({
    path: "test-results/connector-diagnostics.png",
  });
  await page.keyboard.press("Escape");
  const initial = (await state(page)).operations[0]!;
  await expect(
    page
      .getByText("restricted agent is not configured", { exact: true })
      .first(),
  ).toBeVisible();
  const successes = initial.results.filter((r) => r.status === "success");
  expect(successes.length).toBeGreaterThan(0);
  await button("Retry outstanding").click();
  const request = page.waitForResponse(
    (r) =>
      r.url().endsWith("/operations/" + initial.id + "/retry") &&
      r.request().method() === "POST",
  );
  await button("Retry").click();
  expect((await request).ok()).toBeTruthy();
  await expect
    .poll(async () => (await state(page)).operations[0]?.status)
    .toBe("partial");
  const latest = (await state(page)).operations[0]!;
  expect(latest.id).toBe(initial.id);
  expect(latest.results.filter((r) => r.status === "success")).toEqual(
    successes,
  );
  await link("Connectors").click();
  await button("Remove Unenrolled").click();
  await button("Remove from draft").click();
  // Removal must stay outstanding until the agent confirms it. A disconnected
  // manager cannot assume that a worker doesn't exist on a different host.
  await reviewAndApply(page, "partial");
  expect((await state(page)).operations[0]?.results).toContainEqual(
    expect.objectContaining({
      id: "agent-test",
      status: "failed",
      error: "restricted agent is not configured",
    }),
  );
  expect(
    (await state(page)).connectors.some((c) => c.name === "Unenrolled"),
  ).toBe(false);
  await logout(page);
});

test("settings reports update status without modifying the deployment", async ({
  page,
}) => {
  const { button, link } = await login(page);
  await link("Settings").click();
  await expect(
    page.getByRole("heading", { name: "Updates", exact: true }),
  ).toBeVisible();
  const response = await page.request.get("/api/v1/updates");
  expect(response.ok()).toBeTruthy();
  const status = await response.json();
  await expect(
    page
      .getByRole("heading", { name: "cloudflared", exact: true })
      .locator(".."),
  ).toContainText("Installed " + status.installed.cloudflared);
  if (status.disabled) {
    await expect(page.getByText("Update checks disabled")).toBeVisible();
    await expect(button("Check for updates")).toHaveCount(0);
    // Local release metadata fixture. Verify the normal, offline and
    // available states without sending requests to external providers.
    const installed = { ...status.installed, manager: "0.1.0" };
    let report: UpdateStatus = {
      ...status,
      disabled: false,
      verified: true,
      installed,
      latest: installed,
      upstream: installed,
      lastSuccess: new Date().toISOString(),
      project: "hhf-manager",
      tag: "latest",
    };
    await page.route("**/api/v1/state", async (route) => {
      const response = await route.fetch();
      if (!response.ok()) {
        await route.fulfill({ response });
        return;
      }
      await route.fulfill({
        response,
        json: { ...(await response.json()), updates: report },
      });
    });
    await page.route("**/api/v1/updates", (route) =>
      route.request().method() === "POST"
        ? route.fulfill({ json: report })
        : route.fallback(),
    );
    await page.reload();
    await expect(page.getByText("Up to date")).toBeVisible();
    await expect(button("Copy commands")).toBeVisible();
    for (const theme of ["dark", "light"]) {
      const toggle = button(theme === "dark" ? "Dark theme" : "Light theme");
      if (await toggle.isVisible()) await toggle.click();
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({
        path: "test-results/updates-" + theme + ".png",
        fullPage: true,
        animations: "disabled",
      });
    }
    report = { ...report, failure: "unavailable" };
    await button("Check for updates").click();
    await expect(
      page.getByText("Showing the last verified results.", { exact: false }),
    ).toBeVisible();
    await expect(button("Copy commands")).toBeVisible();
    report = { ...report, verified: false };
    await button("Check for updates").click();
    await expect(page.getByText("Unable to verify")).toBeVisible();
    await expect(button("Copy commands")).toHaveCount(0);
    report = {
      ...report,
      verified: true,
      failure: undefined,
      latest: { ...installed, manager: "0.1.1" },
    };
    await button("Check for updates").click();
    await link("Dashboard").click();
    await expect(page.getByText("Update available")).toBeVisible();
    await button("View updates").click();
    await expect(button("Copy commands")).toBeVisible();
  } else if (await button("Check for updates").isEnabled()) {
    const check = page.waitForResponse(
      (r) =>
        r.url().endsWith("/api/v1/updates") && r.request().method() === "POST",
    );
    await button("Check for updates").click();
    expect((await check).ok()).toBe(true);
  }
  await logout(page);
});

test("an admin sees a bounded anonymous failure in the account audit", async ({
  page,
}) => {
  const { button, fill, link } = controls(page);
  const anonymous = "synthetic-audit-user.invalid";
  await page.goto("/");
  expect((await page.request.get("/api/v1/audit")).status()).toBe(401);
  await fill("Username", anonymous);
  await fill("Password", password + "-wrong");
  await button("Sign in").click();
  await expect(page.getByText(/Check your username/)).toBeVisible();
  await fill("Username", "owner");
  await fill("Password", password);
  await button("Sign in").click();
  await link("Settings").click();
  const audit = page.getByRole("region", { name: "Account audit history" });
  await expect(audit.getByText("Failed local sign-in observed")).toHaveCount(1);
  await expect(audit.getByText(anonymous, { exact: false })).toHaveCount(0);
  const response = await page.request.get("/api/v1/audit?limit=1");
  expect(response.ok()).toBeTruthy();
  expect((await response.json()).events).toHaveLength(1);
  await audit.screenshot({ path: "test-results/account-audit.png" });
  await logout(page);
});
