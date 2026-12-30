import { setViewport } from "../test/viewport";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { Page } from "../components/Page";
import { AppShell } from "./AppShell";
vi.mock("./AppNav", () => ({
  AppNav: () => (
    <nav aria-label="Main" className="nav-list">
      <a href="/">First link</a>
      <a href="/settings" aria-current="page">Navigation link</a>
    </nav>
  ),
}));
vi.mock("./shortcuts", () => ({ useShellShortcuts: () => {} }));
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });


it("moves keyboard focus into a mobile drawer and closes from outside it with Escape", async () => {
  setViewport(600);
  const router = createMemoryRouter([{ element: <AppShell />, children: [{ path: "/", element: <Page title="Test">Content</Page> }] }]);
  render(<RouterProvider router={router} />);
  const trigger = screen.getByRole("button", { name: "Open navigation" });
  trigger.focus();
  fireEvent.click(trigger);
  expect(document.querySelector("main")).toHaveAttribute("inert");
  await waitFor(() => expect(screen.getByRole("link", { name: "Navigation link" })).toHaveFocus());
  fireEvent.keyDown(document, { key: "Escape" });
  expect(document.querySelector("main")).not.toHaveAttribute("inert");
  expect(trigger).toHaveFocus();
});

it("falls back to a visible link if the current entry cannot take focus", () => {
  setViewport(600);
  const router = createMemoryRouter([{ element: <AppShell />, children: [{ path: "/", element: <Page title="Test">Content</Page> }] }]);
  render(<RouterProvider router={router} />);
  const trigger = screen.getByRole("button", { name: "Open navigation" });
  const first = screen.getByText("First link");
  const current = screen.getByText("Navigation link");
  vi.spyOn(first, "getClientRects").mockReturnValue([new DOMRect(0, 0, 80, 20)] as unknown as DOMRectList);
  vi.spyOn(current, "focus").mockImplementation(() => {});
  trigger.focus();
  fireEvent.click(trigger);
  expect(first).toHaveFocus();
  fireEvent.keyDown(document, { key: "Escape" });
  expect(trigger).toHaveFocus();
});

it("shows the destination skeleton during lazy navigation and removes it when ready", async () => {
  const { lazy } = await import("react");
  let finish!: (module: { default: () => React.ReactNode }) => void;
  const Pending = lazy(() => new Promise<{ default: () => React.ReactNode }>((resolve) => { finish = resolve; }));
  const router = createMemoryRouter([{ element: <AppShell />, children: [
    { path: "/collections", element: <Page title="Collections">Loaded list</Page> },
    { path: "/settings", element: <Pending /> },
  ] }], { initialEntries: ["/collections"] });
  render(<RouterProvider router={router} />);
  await act(async () => { await router.navigate("/settings"); });
  expect(screen.getByRole("heading", { name: "Settings" })).toBeInTheDocument();
  expect(screen.getByRole("status")).toHaveAttribute("aria-busy", "true");
  expect(screen.getByRole("link", { name: "Navigation link" })).toBeInTheDocument();
  expect(screen.queryByText("Loaded list")).not.toBeInTheDocument();
  await act(async () => { finish({ default: () => <Page title="Settings">Settings loaded</Page> }); });
  expect(screen.getByText("Settings loaded")).toBeInTheDocument();
  expect(screen.queryByRole("status")).not.toBeInTheDocument();
  // The entrance played with the skeleton; the page replacing it only fades in.
  expect(document.querySelector(".page-header")).toHaveAttribute("data-handoff");
  await act(async () => { await router.navigate("/collections"); });
  expect(document.querySelector(".page-header")).not.toHaveAttribute("data-handoff");
});

it("closes the mobile drawer on any navigation, not only nav link clicks", async () => {
  setViewport(600);
  const router = createMemoryRouter([{ element: <AppShell />, children: [
    { path: "/", element: <Page title="Home">Home</Page> },
    { path: "/profile", element: <Page title="Profile">Profile</Page> },
  ] }]);
  render(<RouterProvider router={router} />);
  fireEvent.click(screen.getByRole("button", { name: "Open navigation" }));
  expect(document.querySelector("main")).toHaveAttribute("inert");
  await act(async () => { await router.navigate("/profile"); });
  expect(document.querySelector("main")).not.toHaveAttribute("inert");
});

it("keeps the screen mounted across its own tabs and remounts it for another collection", async () => {
  let mounts = 0;
  function Screen() {
    const [id] = useState(() => ++mounts);
    return <Page title="Collection">mount {id}</Page>;
  }
  const router = createMemoryRouter([{ element: <AppShell />, children: [{ path: "/collections/:name/:tab?", element: <Screen /> }] }], { initialEntries: ["/collections/a"] });
  render(<RouterProvider router={router} />);
  expect(screen.getByText("mount 1")).toBeInTheDocument();
  await act(async () => { await router.navigate("/collections/a/schema"); });
  expect(screen.getByText("mount 1")).toBeInTheDocument();
  await act(async () => { await router.navigate("/collections/b"); });
  expect(screen.getByText("mount 2")).toBeInTheDocument();
});
