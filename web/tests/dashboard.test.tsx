import { readFileSync } from "node:fs";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { App } from "../src/App";
import { Review, ImportTunnel } from "../src/Review";
import { client, writable, type State, type User } from "../src/api";

const state: State = {
  version: 1,
  services: [{ id: "svc", name: "Media", target: "http://media:80" }],
  connectors: [
    {
      id: "home",
      name: "Private network",
      kind: "tailscale",
      hostname: "gateway",
      status: "active",
      enabled: true,
    },
  ],
  routes: [
    {
      id: "r1",
      connectorId: "home",
      serviceId: "svc",
      port: 80,
      status: "active",
    },
  ],
  operations: [],
};
const account: User = {
  id: "owner",
  username: "Local",
  role: "admin",
  totp: false,
};

function setup(user = account, config = state) {
  const fetcher = vi.fn(async (path: string, init: RequestInit) => {
    const endpoint = path.replace("/api/v1", "");
    const result =
      endpoint === "/session"
        ? { user, setup: false, oidc: false, csrf: "csrf-test" }
        : endpoint === "/state"
          ? config
          : endpoint.endsWith("/logs")
            ? { logs: ["Healthy"] }
            : init.method === "POST"
              ? { id: "saved" }
              : {};
    return Response.json(result);
  });
  vi.stubGlobal("fetch", fetcher);
  render(<App />);
  return fetcher;
}
beforeEach(() => {
  history.replaceState(null, "", "/#Services");
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
});

it("keeps observed state and operation history out of draft writes", () => {
  const draft = writable({ ...state, id: "initial" });
  expect(draft).not.toHaveProperty("operations");
  expect(draft.id).toBe("initial");
  expect(draft.routes[0]).not.toHaveProperty("status");
  expect(draft.connectors[0]).not.toHaveProperty("status");
  expect(state.routes[0]?.status).toBe("active");
});

it("lets a viewer inspect logs but exposes no mutation controls", async () => {
  setup({ ...account, role: "viewer" });
  const user = userEvent.setup();
  await screen.findByText("gateway:80");
  expect(screen.queryByText("Add route")).toBeNull();
  expect(screen.queryByText("Users")).toBeNull();
  await user.click(screen.getByText("Connectors"));
  expect(screen.queryByText("Restart")).toBeNull();
  expect(screen.queryByText("Edit connector")).toBeNull();
  await user.click(screen.getByText("Logs"));
  await screen.findByText("Healthy");
});

it("only permits operator changes to private routes", async () => {
  setup(
    { ...account, role: "operator" },
    {
      ...state,
      connectors: [
        ...state.connectors,
        {
          id: "edge",
          name: "Edge",
          kind: "cloudflare",
          enabled: true,
          mode: "managed",
        },
      ],
      routes: [
        ...state.routes,
        {
          id: "public",
          serviceId: "svc",
          connectorId: "edge",
          hostname: "media.example.org",
          access: "protected",
          policyId: "example",
        },
      ],
    },
  );
  await screen.findByText("media.example.org");
  expect(screen.queryByLabelText("Edit Media")).toBeNull();
  expect(screen.queryByLabelText("Edit route media.example.org")).toBeNull();
  expect(screen.getByLabelText("Edit route gateway:80")).toBeDefined();
  await userEvent.click(screen.getByText("Connectors"));
  expect(screen.getAllByText("Restart")).toHaveLength(2);
  expect(screen.queryByText("Stop")).toBeNull();
});

it("cancels with Escape and saves without applying, sending CSRF and the current version", async () => {
  const fetcher = setup();
  const user = userEvent.setup();
  await user.click(await screen.findByText("Add service"));
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(
    fetcher.mock.calls.filter(([, init]) => init.method === "POST"),
  ).toHaveLength(0);
  await user.click(screen.getByText("Add service"));
  await user.type(screen.getByLabelText("Service name"), "Library");
  await user.type(screen.getByLabelText("Destination"), "http://library:8080");
  await user.click(
    screen.getByRole("checkbox", { name: "Add a private Tailscale route" }),
  );
  await user.type(screen.getByLabelText("Private TCP port"), "8080");
  await user.click(screen.getByText("Save draft"));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  const writes = fetcher.mock.calls.filter(
    ([, init]) => init.method === "POST",
  );
  expect(writes).toHaveLength(1);
  const [path, init] = writes[0]!;
  expect(path).toBe("/api/v1/draft");
  expect(init.headers).toMatchObject({ "X-CSRF-Token": "csrf-test" });
  const body = JSON.parse(String(init.body));
  expect(body.version).toBe(state.version);
  expect(body.services[1].name).toBe("Library");
  expect(body.routes[1]).toMatchObject({
    connectorId: "home",
    port: 8080,
    serviceId: body.services[1].id,
  });
});

it("requires explicit confirmation before submitting a public exception", async () => {
  const send = vi.fn(async () => Response.json({ id: "op" }));
  vi.stubGlobal("fetch", send);
  render(
    <Review
      api={client("test")}
      admin
      active={state}
      draft={{ ...state, id: "draft" }}
      done={() => {}}
      cancel={() => {}}
      review={{
        reviewId: "preview",
        warnings: [],
        changes: [],
        publicHosts: ["media.example.org"],
      }}
    />,
  );
  const apply = screen.getByText("Apply changes");
  expect(apply.hasAttribute("disabled")).toBe(true);
  expect(screen.getByText("media.example.org")).toBeDefined();
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(apply);
  expect(send).toHaveBeenCalledWith(
    "/api/v1/drafts/draft/apply",
    expect.objectContaining({
      body: JSON.stringify({ reviewId: "preview", confirmPublic: true }),
    }),
  );
});

it("offers a one-time legacy import only before the first apply", async () => {
  const fetcher = setup(account, {
    ...state,
    version: 0,
    services: [],
    connectors: [],
    routes: [],
  });
  await userEvent.click(await screen.findByText("Import legacy settings"));
  await userEvent.click(screen.getByText("Import draft"));
  expect(fetcher).toHaveBeenCalledWith(
    "/api/v1/legacy",
    expect.objectContaining({ method: "POST", body: "{}" }),
  );
});

it("rejects stale reviews without suppressing the server explanation", async () => {
  vi.stubGlobal("fetch", async () =>
    Response.json({ error: "Review expired" }, { status: 409 }),
  );
  await expect(
    client("csrf").post(
      "/drafts/{id}/apply",
      { confirmPublic: false, reviewId: "old" },
      "stale",
    ),
  ).rejects.toThrow("Review expired");
});

it("uses the registry theme without new colors or theme overrides", () => {
  const css = readFileSync("src/layout.css", "utf8");
  expect(css).not.toMatch(
    /#[a-f0-9]{3,8}\b|(?:oklch|hsl|rgb)a?\(|--[\w-]+\s*:|\.dark\b|@theme|:root|var\(--color-/i,
  );
  expect(css).toMatch(/prefers-reduced-motion/);
});

it("starts new Cloudflare routes protected and preserves the draft revision", async () => {
  const fetcher = setup(account, {
    ...state,
    draft: {
      version: 1,
      id: "reviewed-config",
      services: state.services,
      routes: [],
      connectors: [
        {
          id: "edge",
          kind: "cloudflare",
          mode: "managed",
          name: "Shared tunnel",
          enabled: true,
        },
      ],
    },
  });
  const user = userEvent.setup();
  await user.click(await screen.findByText("Add route"));
  expect(screen.getByText("Require Cloudflare Access")).toBeDefined();
  const access = screen.getByLabelText("Access policy ID") as HTMLInputElement;
  expect(access.required).toBe(true);
  await user.type(
    screen.getByLabelText("Public hostname"),
    "books.example.org",
  );
  await user.type(access, "allow-books");
  await user.click(screen.getByText("Save draft"));
  const saved = fetcher.mock.calls.find(([url]) => url === "/api/v1/draft");
  expect(saved).toBeDefined();
  expect(JSON.parse(String(saved?.[1].body))).toMatchObject({
    id: "reviewed-config",
    version: 1,
    routes: [
      {
        access: "protected",
        policyId: "allow-books",
        hostname: "books.example.org",
        connectorId: "edge",
      },
    ],
  });
});

it("keeps external ownership when the import lacks a verified backup", async () => {
  const send = vi.fn();
  vi.stubGlobal("fetch", send);
  render(
    <ImportTunnel
      api={client("test")}
      id="edge"
      done={() => {}}
      cancel={() => {}}
      snapshot={{
        backupId: "",
        version: 5,
        routes: [],
        warnings: ["Unsupported ingress"],
      }}
    />,
  );
  expect(screen.getByText("Unsupported ingress")).toBeDefined();
  await userEvent.click(screen.getByRole("checkbox"));
  expect(screen.getByText("Create import draft").hasAttribute("disabled")).toBe(
    true,
  );
  expect(send).not.toHaveBeenCalled();
});

it("only retries the latest incomplete operation after confirmation", async () => {
  const fetcher = setup(account, {
    ...state,
    operations: [
      {
        id: "new",
        status: "partial",
        createdAt: "2026-12-08T01:02:03Z",
        results: [
          { id: "r1", name: "Media", status: "success" },
          {
            id: "r2",
            name: "Studio",
            status: "failed",
            error: "Provider offline",
          },
        ],
      },
      {
        id: "old",
        status: "failed",
        createdAt: "2026-12-07T01:02:03Z",
        results: [],
      },
    ],
  });
  const user = userEvent.setup();
  await user.click(await screen.findByText("Operations"));
  await screen.findByText("Provider offline");
  await user.click(screen.getByText("Retry outstanding"));
  expect(
    fetcher.mock.calls.filter(([, init]) => init.method === "POST"),
  ).toHaveLength(0);
  await user.click(screen.getByText("Retry"));
  expect(fetcher).toHaveBeenCalledWith(
    "/api/v1/operations/new/retry",
    expect.objectContaining({ method: "POST", body: "{}" }),
  );
});

it("reports applied route health and HHF project links on the dashboard", async () => {
  history.replaceState(null, "", "/");
  setup();
  await screen.findByRole("heading", { name: "Dashboard" });
  await screen.findByText("http://media:80");
  expect(screen.getAllByText("100%")).toHaveLength(2);
  expect(screen.getByText("v0.1.0-dev")).toBeDefined();
  expect(
    screen
      .getAllByRole("link", { name: "Community forum" })[0]
      ?.getAttribute("href"),
  ).toBe("https://forum.hhf.technology");
  await userEvent.click(screen.getByRole("button", { name: "Explore Routes" }));
  await screen.findByText("gateway:80");
});
