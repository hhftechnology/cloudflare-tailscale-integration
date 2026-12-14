import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { AuditHistory } from "../src/AuditHistory";
import { client } from "../src/api";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("renders recent account activity and refreshes to the empty state", async () => {
  const request = vi
    .fn()
    .mockResolvedValueOnce(
      Response.json({
        events: [
          {
            at: 1780000000,
            event: "set-role-viewer",
            actor: "Admin",
            target: "Member",
          },
          { at: 1779999900, event: "login-failed" },
        ],
      }),
    )
    .mockResolvedValueOnce(Response.json({ events: [] }));
  vi.stubGlobal("fetch", request);
  render(<AuditHistory api={client()} />);
  await screen.findByRole("list", { name: "Recent account events" });
  expect(screen.getByText("Actor: Admin")).toBeDefined();
  expect(screen.getByText("Account: Member")).toBeDefined();
  expect(screen.getByText("Failed local sign-in observed")).toBeDefined();
  await userEvent.click(screen.getByRole("button", { name: "Refresh" }));
  await screen.findByText("No account events recorded.");
  expect(request.mock.calls.map(([path]) => path)).toEqual([
    "/api/v1/audit",
    "/api/v1/audit",
  ]);
});

it("handles an unavailable audit endpoint without showing an activity list", async () => {
  vi.stubGlobal(
    "fetch",
    vi
      .fn()
      .mockResolvedValue(
        Response.json(
          { error: "Account storage unavailable" },
          { status: 503 },
        ),
      ),
  );
  render(<AuditHistory api={client()} />);
  await screen.findByText("Account storage unavailable");
  expect(screen.queryByRole("list")).toBeNull();
});
