import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { drawerPopup } from "../yads/components/Drawer/styles";
import { ResizeHandle } from "../yads/components/Resize/ResizeHandle";

afterEach(cleanup);

it("positions a bottom drawer using the snap offset, swipe and stack", () => {
  expect(drawerPopup({ side: "bottom" }).split(" ")).toContain(
    "translate-y-[calc(var(--drawer-snap-point-offset,0px)+var(--drawer-swipe-movement-y,0px)-var(--drawer-stack))]",
  );
});

it("resizes and ends a drag only for the pointer that started it", () => {
  const resize = vi.fn();
  const start = vi.fn();
  const end = vi.fn();
  render(
    <ResizeHandle
      label="Resize column"
      orientation="vertical"
      value={100}
      min={50}
      max={200}
      onResize={resize}
      onResizeStart={start}
      onResizeEnd={end}
    />,
  );
  const handle = screen.getByRole("separator", { name: "Resize column" });
  const captured = new Set<number>();
  handle.setPointerCapture = vi.fn((id) => {
    captured.add(id);
  });
  handle.hasPointerCapture = (id) => captured.has(id);
  handle.releasePointerCapture = (id) => {
    captured.delete(id);
  };

  fireEvent.pointerDown(handle, { pointerId: 1, button: 0, clientX: 100 });
  fireEvent.pointerDown(handle, { pointerId: 2, button: 0, clientX: 50 });
  fireEvent.pointerMove(handle, { pointerId: 2, clientX: 60 });
  fireEvent.pointerUp(handle, { pointerId: 2 });
  fireEvent.pointerCancel(handle, { pointerId: 2 });
  expect(start).toHaveBeenCalledTimes(1);
  expect(handle.setPointerCapture).toHaveBeenCalledExactlyOnceWith(1);
  expect(resize).not.toHaveBeenCalled();
  expect(end).not.toHaveBeenCalled();

  fireEvent.pointerMove(handle, { pointerId: 1, clientX: 120 });
  expect(resize).toHaveBeenCalledExactlyOnceWith(120);
  fireEvent.pointerCancel(handle, { pointerId: 1 });
  expect(end).toHaveBeenCalledTimes(1);
  expect(captured.size).toBe(0);

  fireEvent.pointerDown(handle, { pointerId: 2, button: 0, clientX: 50 });
  fireEvent.pointerMove(handle, { pointerId: 2, clientX: 65 });
  expect(start).toHaveBeenCalledTimes(2);
  expect(resize).toHaveBeenLastCalledWith(115);
  fireEvent.pointerUp(handle, { pointerId: 2 });
  expect(end).toHaveBeenCalledTimes(2);
});
