import { expect, it, vi, afterEach } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { availability, commands, Updates, UpdateBanner } from "../src/Updates";
import type { UpdateStatus } from "../src/api";

const installed = {
  manager: "0.1.9",
  cloudflared: "2026.12.0",
  tailscale: "1.106.5",
  revision: "a".repeat(40),
};
const fixture: UpdateStatus = {
  verified: true,
  disabled: false,
  installed,
  latest: installed,
  upstream: installed,
  lastSuccess: new Date().toISOString(),
  advanced: false,
  tag: "latest",
  registry: "",
  project: "my-project",
};
afterEach(cleanup);

it("distinguishes released, pending, stale and unverified versions", () => {
  expect(availability(fixture)).toBe("Up to date");
  expect(
    availability({
      ...fixture,
      upstream: { ...installed, tailscale: "1.108.0" },
    }),
  ).toMatch(/awaiting/);
  const latest = { ...installed, manager: "0.1.10" };
  expect(availability({ ...fixture, latest })).toBe("Update available");
  expect(
    availability({
      ...fixture,
      latest: { ...latest, fixes: ["Verified fix"] },
    }),
  ).toMatch(/^Security/);
  expect(availability({ ...fixture, verified: false, latest })).toBe(
    "Unable to verify",
  );
  expect(availability({ ...fixture, lastSuccess: "2025-01-01" })).toBe(
    "Up to date",
  );
});
it("uses the chosen project, registry, Kiri and matching immutable worker image", () => {
  const simple = commands(fixture, false, "dev");
  expect(simple).toContain("compose -p my-project");
  expect(simple).not.toContain("agent");
  const worker = commands(
    {
      ...fixture,
      advanced: true,
      registry: "ghcr.io/hhftechnology/cloudflare-tailscale-integration",
    },
    true,
    "v0.1.10",
  );
  for (const word of [
    "--context kiri",
    "ghcr.io/",
    "v0.1.10-worker",
    "CTI_WORKER_IMAGE",
    "compose.advanced.yml",
    ".local/images.env",
    "image inspect",
    "pull agent manager",
  ])
    expect(worker).toContain(word);
  expect(commands(fixture, true, "dev;echo")).toBe("");
  expect(commands({ ...fixture, registry: "test;echo" }, true, "dev")).toBe("");
});
it("only an admin can request a refresh or copy deployment commands", async () => {
  const refresh = vi.fn();
  const view = render(
    <Updates
      admin={false}
      status={fixture}
      busy={false}
      refresh={refresh}
      requestFailed={false}
    />,
  );
  expect(screen.queryByText("Check for updates")).toBeNull();
  expect(screen.queryByText("Copy commands")).toBeNull();
  view.rerender(
    <Updates
      admin
      status={fixture}
      busy={false}
      refresh={refresh}
      requestFailed={false}
    />,
  );
  await userEvent.click(screen.getByText("Check for updates"));
  expect(refresh).toHaveBeenCalledWith();
  expect(screen.getByText("Copy commands")).toBeDefined();
  view.rerender(
    <UpdateBanner status={{ ...fixture, verified: false }} open={refresh} />,
  );
  expect(screen.queryByText("Unable to verify")).toBeNull();
});

it("keeps verified release details while reporting a rate limit in Settings", () => {
  const refresh = vi.fn();
  render(
    <Updates
      admin
      status={{
        ...fixture,
        failure: "rate_limited",
        retryAt: new Date(Date.now() + 60_000).toISOString(),
      }}
      busy={false}
      refresh={refresh}
      requestFailed={false}
    />,
  );
  expect(screen.getByRole("status").textContent).toContain(
    "Showing the last verified results",
  );
  expect(
    (
      screen.getByRole("button", {
        name: "Check for updates",
      }) as HTMLButtonElement
    ).disabled,
  ).toBe(true);
  expect(screen.getByText("Up to date")).toBeDefined();
});

it("reports checking rather than failing before the first state arrives", () => {
  const refresh = vi.fn();
  const props = { admin: true, busy: false, refresh, requestFailed: false };
  const { rerender } = render(<Updates {...props} status={undefined} />);
  expect(screen.getByText("Checking versions…")).toBeDefined();
  expect(screen.queryByText("Unable to verify")).toBeNull();
  expect(
    (screen.getByRole("button", { name: "Checking…" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  rerender(
    <Updates {...props} status={{ ...fixture, verified: false }} busy />,
  );
  expect(screen.getByText("Checking versions…")).toBeDefined();
  rerender(<Updates {...props} status={fixture} />);
  expect(screen.getByText("Up to date")).toBeDefined();
});

it.each([
  ["rate_limited", "GitHub rate limit reached."],
  ["invalid_metadata", "GitHub release metadata did not pass verification."],
  ["unavailable", "The latest update check could not reach GitHub."],
] as const)(
  "reports %s in Settings without a global banner",
  (failure, message) => {
    const status = { ...fixture, verified: false, failure };
    const open = vi.fn();
    render(
      <>
        <Updates
          admin
          status={status}
          busy={false}
          refresh={open}
          requestFailed={false}
        />
        <UpdateBanner status={status} open={open} />
      </>,
    );
    expect(screen.getByRole("status").textContent).toContain(message);
    expect(screen.getAllByText("Unable to verify")).toHaveLength(1);
    expect(screen.queryByText("View updates")).toBeNull();
  },
);
