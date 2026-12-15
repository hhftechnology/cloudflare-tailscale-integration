import { expect, test } from "@playwright/test";
import type { State } from "../src/api";

if (process.env.E2E_MIGRATION === "1") {
  test("legacy ports require an import and remain inactive until review", async ({
    page,
    baseURL,
  }) => {
    const token = process.env.E2E_SETUP_TOKEN;
    const password = process.env.E2E_PASSWORD;
    if (!token || !password) throw new Error("Disposable setup required");
    await page.route("**/*", (route) =>
      new URL(route.request().url()).origin === baseURL
        ? route.continue()
        : route.abort(),
    );
    const click = (name: string) =>
      page.getByRole("button", { name, exact: true }).click();
    const state = async (): Promise<State> =>
      (await page.request.get("/api/v1/state")).json();
    await page.goto("/");
    await page.getByLabel("Username", { exact: true }).fill("owner");
    await page.getByLabel("Password", { exact: true }).fill(password);
    await page.getByLabel("Setup token", { exact: true }).fill(token);
    await click("Create admin");
    await expect(page.getByText("Migration required")).toBeVisible();
    await page.getByRole("link", { name: "Services", exact: true }).click();
    await expect(page.getByRole("button", { name: "Add service" })).toHaveCount(
      0,
    );
    await click("Import legacy settings");
    await click("Import draft");
    await click("Review changes");
    const before = await state();
    expect(before.version).toBe(0);
    expect(before.routes).toHaveLength(0);
    expect(before.draft?.routes.map((r) => r.port)).toEqual([8100, 8101]);
    await expect(page.getByRole("dialog")).toContainText("tcp://app:8100");
    await click("Apply changes");
    await expect.poll(async () => (await state()).version).toBe(1);
    await page.reload();
    await page.getByRole("link", { name: "Services", exact: true }).click();
    await expect(page.getByText("Migration required")).toHaveCount(0);
    expect((await state()).connectors[0]?.enabled).toBe(false);
    await expect(
      page.getByRole("button", { name: "Import legacy settings" }),
    ).toHaveCount(0);
  });
}
