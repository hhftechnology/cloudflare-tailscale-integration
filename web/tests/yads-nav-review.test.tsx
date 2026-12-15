import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { dismissesOverlay } from "../yads/components/Nav/dismiss";
import { NavItem } from "../yads/components/Nav/NavItem";
import { SideNav } from "../yads/components/Nav/SideNav";

afterEach(cleanup);

it("only dismisses for enabled rows in the current overlay", () => {
  const outerDismiss = vi.fn();
  const innerDismiss = vi.fn();
  render(
    <div
      data-nav-overlay=""
      data-testid="overlay"
      onClick={(event) => {
        if (dismissesOverlay(event)) outerDismiss();
      }}
    >
      <h2>Workspace</h2>
      <NavItem href="#inbox">
        <strong>Inbox</strong>
      </NavItem>
      <NavItem aria-expanded={false}>Browse</NavItem>
      <NavItem disabled>Disabled</NavItem>
      <NavItem aria-disabled="true">Unavailable</NavItem>
      <div
        data-nav-overlay=""
        onClick={(event) => {
          if (dismissesOverlay(event)) innerDismiss();
        }}
      >
        <NavItem>Nested action</NavItem>
      </div>
    </div>,
  );
  fireEvent.click(screen.getByTestId("overlay"));
  fireEvent.click(screen.getByRole("heading", { name: "Workspace" }));
  fireEvent.click(screen.getByRole("button", { name: "Browse" }));
  fireEvent.click(screen.getByRole("button", { name: "Disabled" }));
  fireEvent.click(screen.getByRole("button", { name: "Unavailable" }));
  expect(outerDismiss).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Nested action" }));
  expect(innerDismiss).toHaveBeenCalledOnce();
  expect(outerDismiss).not.toHaveBeenCalled();
  fireEvent.click(screen.getByText("Inbox"));
  expect(outerDismiss).toHaveBeenCalledOnce();
});

it("names rich collapsed rows and keeps disabled overrides inert", () => {
  const activate = vi.fn();
  render(
    <SideNav aria-label="Collapsed rail" collapsed>
      <NavItem href="#inbox">
        <strong>Inbox</strong>
      </NavItem>
      <NavItem href="#broken" disabled onClick={activate}>
        Disabled link
      </NavItem>
      <NavItem
        disabled
        onClick={activate}
        render={<a href="#broken" onClick={activate} />}
      >
        Disabled override
      </NavItem>
      <NavItem disabled onClick={activate}>
        Disabled button
      </NavItem>
      <NavItem render={<a href="#working" onClick={activate} />}>
        Enabled override
      </NavItem>
    </SideNav>,
  );
  expect(screen.getByRole("link", { name: "Inbox" })).toBeTruthy();
  for (const label of [
    "Disabled link",
    "Disabled override",
    "Disabled button",
  ]) {
    const row = screen.getByLabelText(label);
    expect(row.hasAttribute("data-disabled")).toBe(true);
    expect(row.hasAttribute("href")).toBe(false);
    expect(row.tabIndex).toBe(-1);
    fireEvent.click(row);
  }
  expect(activate).not.toHaveBeenCalled();
  const override = screen.getByRole("link", { name: "Enabled override" });
  expect(override.getAttribute("href")).toBe("#working");
  fireEvent.click(override);
  expect(activate).toHaveBeenCalledOnce();
});

it("keeps the configured rail width and caller styles without a resize handle", () => {
  render(
    <>
      <SideNav
        aria-label="Custom rail"
        defaultWidth={280}
        style={{ color: "inherit" }}
      >
        {null}
      </SideNav>
      <SideNav aria-label="Default rail">{null}</SideNav>
    </>,
  );
  const custom = screen.getByRole("navigation", { name: "Custom rail" });
  expect(custom.style.getPropertyValue("--side-nav-width")).toBe("280px");
  expect(custom.style.color).toBe("inherit");
  expect(custom.classList.contains("w-(--side-nav-width)")).toBe(true);
  expect(
    screen
      .getByRole("navigation", { name: "Default rail" })
      .classList.contains("w-56"),
  ).toBe(true);
});

it("preserves a manual group close until a different row becomes selected", () => {
  const rail = (selected: "first" | "second", includeNewRow = false) => (
    <SideNav aria-label="Projects rail">
      <SideNav.Group label="Projects">
        {includeNewRow && <NavItem href="#new">New row</NavItem>}
        <NavItem href="#first" selected={selected === "first"}>
          First
        </NavItem>
        <NavItem href="#second" selected={selected === "second"}>
          Second
        </NavItem>
      </SideNav.Group>
    </SideNav>
  );
  const { rerender } = render(rail("first"));
  const group = screen.getByRole("button", { name: "Projects" });
  expect(group.getAttribute("aria-expanded")).toBe("true");
  fireEvent.click(group);
  expect(group.getAttribute("aria-expanded")).toBe("false");
  rerender(rail("first"));
  expect(group.getAttribute("aria-expanded")).toBe("false");
  rerender(rail("first", true));
  expect(group.getAttribute("aria-expanded")).toBe("false");
  rerender(rail("second"));
  expect(group.getAttribute("aria-expanded")).toBe("true");
});
