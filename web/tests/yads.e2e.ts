import { expect, test, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import type { State } from "../src/api";

const fixture = {
  version: 1,
  services: [
    {
      id: "media",
      name: "Media library",
      target: "http://media-workspace.demo.internal:8080",
    },
  ],
  connectors: [
    {
      id: "lab",
      kind: "cloudflare",
      name: "Lab tunnel",
      mode: "external",
      enabled: false,
    },
  ],
  routes: [
    {
      id: "preview",
      connectorId: "lab",
      serviceId: "media",
      hostname: "archive-and-team-knowledge-base.preview.example.com",
      access: "protected",
      status: "active",
    },
  ],
  operations: [],
} satisfies State;
const auditHistory = {
  events: [
    { at: 1765800000, event: "login", actor: "demo-admin" },
    { at: 1765800010, event: "create-viewer", actor: "demo-admin" },
  ],
};
type Reply = { json: object; status?: number };
function gate<T>() {
  let release!: (result: T) => void;
  const promise = new Promise<T>((resolve) => (release = resolve));
  return { promise, release };
}
async function stub(
  page: Page,
  {
    role = "admin",
    state,
    audit,
    users,
  }: {
    role?: "admin" | "viewer";
    state?: () => Promise<Reply>;
    audit?: () => Promise<Reply>;
    users?: () => Promise<Reply>;
  } = {},
) {
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.slice(7);
    switch (path) {
      case "/session":
        return route.fulfill({
          json: {
            user: { id: "demo", username: "demo-admin", role, totp: false },
            csrf: "synthetic",
            setup: false,
            oidc: false,
          },
        });
      case "/state":
        return route.fulfill(state ? await state() : { json: fixture });
      case "/audit":
        return route.fulfill(audit ? await audit() : { json: auditHistory });
      case "/users":
        return route.fulfill(users ? await users() : { json: { users: [] } });
      default:
        throw new Error("Unexpected request in read-only UI test: " + path);
    }
  });
}

const heading = (page: Page, name: string) =>
  page.getByRole("heading", { name, exact: true, level: 1 });
const navigation = (page: Page) =>
  page.getByRole("navigation", { name: "Dashboard", exact: true });
const mobileTrigger = (page: Page) =>
  navigation(page).locator('button[aria-haspopup="dialog"]');
async function accessible(page: Page) {
  const { violations } = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(violations).toEqual([]);
}

test.skip(
  process.env.E2E_MIGRATION === "1",
  "Standard dashboard, not migration",
);

test("native desktop rail keeps its logo, keyboard focus, and browser history", async ({
  page,
}) => {
  await stub(page);
  await page.goto("/#Services");
  await expect(heading(page, "Services")).toBeVisible();
  const nav = navigation(page);
  await expect(nav.getByRole("link", { name: "Services" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  const logo = nav.locator("img").first();
  const start = await logo.boundingBox();
  expect(start).not.toBeNull();
  const collapse = nav.getByRole("button", { name: "Collapse", exact: true });
  await collapse.focus();
  await page.keyboard.press("Enter");
  await expect
    .poll(async () => Math.round((await nav.boundingBox())!.width))
    .toBe(56);
  await expect(
    nav.getByRole("button", { name: "Expand", exact: true }),
  ).toBeFocused();
  const end = await logo.boundingBox();
  expect(end).not.toBeNull();
  expect(Math.abs(end!.x - start!.x)).toBeLessThan(2);
  await page.keyboard.press("Enter");
  await expect
    .poll(async () => Math.round((await nav.boundingBox())!.width))
    .toBe(224);
  await nav.getByRole("link", { name: "Connectors" }).click();
  await expect(heading(page, "Connectors")).toBeVisible();
  await page.goBack();
  await expect(heading(page, "Services")).toBeVisible();
  await page.goForward();
  await expect(heading(page, "Connectors")).toBeVisible();
  await accessible(page);
});

for (const [width, role] of [
  [320, "viewer"],
  [390, "admin"],
] as const) {
  test(`native mobile sheet handles keyboard navigation at ${width}px (${role})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 780 });
    await page.emulateMedia({ reducedMotion: "reduce" });
    await stub(page, { role });
    await page.goto("/#Services");
    const trigger = mobileTrigger(page);
    await expect(trigger).toHaveAccessibleName("Services");
    const endpoint = page.getByText(
      "archive-and-team-knowledge-base.preview.example.com",
      { exact: true },
    );
    await expect(endpoint).toBeVisible();
    const content = await page.locator(".route").boundingBox();
    const destination = await page.locator(".route-endpoint").boundingBox();
    expect(destination!.width).toBeGreaterThan(content!.width * 0.8);
    await trigger.focus();
    await page.keyboard.press("Enter");
    const sheet = page.getByRole("dialog", { name: "Dashboard", exact: true });
    await expect(sheet).toBeVisible();
    const maxDuration = await sheet.evaluate((node) =>
      Math.max(
        ...getComputedStyle(node)
          .transitionDuration.split(",")
          .map(
            (value) =>
              parseFloat(value) * (value.trim().endsWith("ms") ? 1 : 1000),
          ),
      ),
    );
    expect(maxDuration).toBeLessThanOrEqual(1);
    await expect(sheet.getByRole("link", { name: "Services" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    await expect(sheet.getByRole("link", { name: "Users" })).toHaveCount(
      role === "viewer" ? 0 : 1,
    );
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();
    await expect(trigger).toBeFocused();
    await page.keyboard.press("Enter");
    await sheet.getByRole("link", { name: "Settings" }).click();
    await expect(sheet).toBeHidden();
    await expect(heading(page, "Settings")).toBeVisible();
    await expect(trigger).toHaveAccessibleName("Settings");
    await expect
      .poll(() => page.evaluate(() => document.documentElement.scrollWidth))
      .toBeLessThanOrEqual(width);
    await accessible(page);
  });
}

test("mobile sheet stays open on headings and closes on entering desktop", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 780 });
  await stub(page);
  await page.goto("/#Services");
  const trigger = mobileTrigger(page);
  await trigger.click();
  const sheet = page.getByRole("dialog", { name: "Dashboard", exact: true });
  await expect(sheet).toBeVisible();
  await sheet.getByText("Workspace", { exact: true }).click();
  await expect(sheet).toBeVisible();

  await page.setViewportSize({ width: 768, height: 780 });
  await expect(sheet).toBeHidden();
  await navigation(page).getByRole("link", { name: "Connectors" }).click();
  await expect(heading(page, "Connectors")).toBeVisible();

  await page.setViewportSize({ width: 390, height: 780 });
  await expect(sheet).toBeHidden();
  await expect(trigger).toBeVisible();
});

test("cold state failure presents an inline retry and can recover", async ({
  page,
}) => {
  const first = gate<Reply>();
  let calls = 0;
  await stub(page, {
    state: () =>
      ++calls === 1 ? first.promise : Promise.resolve({ json: fixture }),
  });
  await page.goto("/#Services");
  const main = page.getByRole("main");
  await expect(
    main.getByText("Loading configuration…", { exact: true }),
  ).toBeAttached();
  first.release({
    json: { error: "Demo state temporarily unavailable" },
    status: 503,
  });
  const retry = main.getByRole("button", { name: "Retry", exact: true });
  await expect(retry).toBeVisible();
  await retry.click();
  await expect(
    main.getByRole("heading", { name: "Media library" }),
  ).toBeVisible();
});

test("audit refresh keeps previous rows and keyboard focus while loading", async ({
  page,
}) => {
  const refresh = gate<Reply>();
  const retry = gate<Reply>();
  let calls = 0;
  await stub(page, {
    audit: () => {
      switch (++calls) {
        case 1:
          return Promise.resolve({ json: auditHistory });
        case 2:
          return refresh.promise;
        default:
          return retry.promise;
      }
    },
  });
  await page.goto("/#Settings");
  const history = page.getByRole("region", { name: "Account audit history" });
  const row = history.getByText("Created account · viewer", { exact: true });
  await expect(row).toBeVisible();
  const prior = await history.boundingBox();
  const button = history.getByRole("button", { name: "Refresh", exact: true });
  const busyButton = history.getByRole("button", {
    name: "Refreshing…",
    exact: true,
  });
  await button.focus();
  await page.keyboard.press("Enter");
  await expect(
    history.getByText("Refreshing account activity…", { exact: true }),
  ).toBeAttached();
  await expect(row).toBeVisible();
  await expect(busyButton).toBeVisible();
  await expect(busyButton).toBeDisabled();
  await expect(busyButton).toBeFocused();
  await page.keyboard.press("Enter");
  expect(calls).toBe(2);
  const pending = await history.boundingBox();
  expect(Math.abs(pending!.height - prior!.height)).toBeLessThan(2);
  refresh.release({
    json: { error: "Demo audit temporarily unavailable" },
    status: 503,
  });
  const error = history.getByText("Demo audit temporarily unavailable");
  await expect(error).toBeVisible();
  await expect(row).toBeVisible();
  await expect(button).toBeEnabled();
  await page.keyboard.press("Enter");
  await expect(busyButton).toBeVisible();
  await expect(busyButton).toBeFocused();
  await expect(error).toBeVisible();
  await expect(row).toBeVisible();

  retry.release({ json: { events: [] } });
  await expect(history.getByText("No account events recorded.")).toBeVisible();
  await expect(error).toHaveCount(0);
  await expect(button).toBeEnabled();
  expect(calls).toBe(3);
});

test("Users distinguishes slow and empty responses from a failed refresh", async ({
  page,
}) => {
  const cold = gate<Reply>();
  const refresh = gate<Reply>();
  let count = 0;
  await stub(page, {
    users: () => (++count === 1 ? cold.promise : refresh.promise),
  });
  await page.goto("/#Users");
  const main = page.getByRole("main");
  await expect(main.getByText("Loading users…")).toBeAttached();
  await expect(main.locator('[aria-busy="true"]')).toHaveCount(1);
  await expect(main.getByText("No users found.")).toHaveCount(0);
  cold.release({ json: { users: [] } });
  await expect(main.getByText("No users found.")).toBeVisible();
  await page.getByRole("button", { name: "Refresh state" }).click();
  await expect(main.getByText("No users found.")).toBeVisible();
  refresh.release({ json: { error: "Unavailable" }, status: 503 });
  await expect(main.getByText("Showing previously loaded users")).toBeVisible();
  await expect(main.getByText("No users found.")).toBeVisible();
});
