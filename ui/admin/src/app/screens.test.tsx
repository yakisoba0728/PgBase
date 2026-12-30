import { Suspense } from "react";
import { act, render, screen as view } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { preloadScreen, screen } from "./screens";

it("loads a screen ahead on its path, once, and then renders it without the fallback", async () => {
  const load = vi.fn(async () => ({ Ready: () => <p>ready</p> }));
  const Ready = screen("ready-test", load, "Ready");
  preloadScreen("/ready-test/sub");
  preloadScreen("/ready-test");
  preloadScreen("/other");
  await act(async () => {});
  expect(load).toHaveBeenCalledOnce();
  render(<Suspense fallback={<p>fallback</p>}><Ready /></Suspense>);
  expect(view.getByText("ready")).toBeInTheDocument();
  expect(view.queryByText("fallback")).toBeNull();
});

it("leaves the shell and unrelated screens out of a guest preload", async () => {
  const load = vi.fn(async () => ({ Form: () => <p>form</p> }));
  const shell = vi.fn(async () => ({ Shell: () => <p>shell</p> }));
  const other = vi.fn(async () => ({ Other: () => <p>other</p> }));
  const Shell = screen(null, shell, "Shell");
  screen("guest-test", load, "Form");
  screen("guest-test-other", other, "Other");
  preloadScreen("/guest-test");
  await act(async () => {});
  expect(load).toHaveBeenCalledOnce();
  expect(shell).not.toHaveBeenCalled();
  expect(other).not.toHaveBeenCalled();
  Shell.preload();
  Shell.preload();
  await act(async () => {});
  expect(shell).toHaveBeenCalledOnce();
});

it("retries a failed speculative download on the next visit", async () => {
  const load = vi.fn(async () => ({ Ready: () => <p>recovered</p> }));
  load.mockRejectedValueOnce(new Error("offline"));
  const Ready = screen("retry-test", load, "Ready");
  preloadScreen("/retry-test");
  await act(async () => {});
  render(<Suspense fallback={<p>fallback</p>}><Ready /></Suspense>);
  expect(await view.findByText("recovered")).toBeInTheDocument();
  expect(load).toHaveBeenCalledTimes(2);
});
