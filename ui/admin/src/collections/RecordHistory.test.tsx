import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import * as records from "../api/records";
import { setLanguage } from "../i18n";
import { RecordHistory } from "./RecordHistory";

function renderHistory() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<QueryClientProvider client={client}><RecordHistory collection="posts" recordId="r1" /></QueryClientProvider>);
  return container.querySelector("details")!;
}

function open(details: HTMLDetailsElement) {
  details.open = true;
  fireEvent(details, new Event("toggle"));
}

beforeEach(() => setLanguage("en"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); });

it("loads the history only when opened and pages to older changes", async () => {
  const list = vi.spyOn(records, "listRecordHistory").mockImplementation(async (_collection, _id, params) => {
    if (params?.before === 2) {
      return { items: [{ eventId: "e1", operation: "create", version: 1, changedFields: [], actor: { kind: "service", id: "s1", name: "nightly import" }, requestId: "req-create-1", committedAt: "2026-11-01T00:00:00Z" }] };
    }
    return {
      items: [
        { eventId: "e3", operation: "delete", previousVersion: 2, version: 3, changedFields: [], actor: { kind: "anonymous", id: "a1" }, requestId: "req-delete-1", committedAt: "2026-11-03T00:00:00Z" },
        { eventId: "e2", operation: "update", previousVersion: 1, version: 2, changedFields: ["title", "status"], actor: { kind: "administrator", id: "admin-1", name: "ops@example.test" }, requestId: "req-update-1", committedAt: "2026-11-02T00:00:00Z" },
      ],
      nextBefore: 2,
    };
  });
  const details = renderHistory();
  expect(list).not.toHaveBeenCalled();
  open(details);
  const history = within(await screen.findByRole("list", { name: "History" }));
  expect(list).toHaveBeenCalledWith("posts", "r1", { before: undefined }, expect.any(AbortSignal));
  expect(history.getByText("Deleted")).toBeInTheDocument();
  expect(history.getByText("Anonymous")).toBeInTheDocument();
  expect(history.getByText("Administrator · ops@example.test")).toBeInTheDocument();
  expect(history.getByText("Changed: title, status")).toBeInTheDocument();
  expect(history.getByText("Request req-update-1")).toBeInTheDocument();

  fireEvent.click(screen.getByRole("button", { name: "Load more" }));
  expect(await history.findByText("Service token · nightly import")).toBeInTheDocument();
  expect(list).toHaveBeenCalledWith("posts", "r1", { before: 2 }, expect.any(AbortSignal));
});

it("says so when a record has no recorded changes", async () => {
  vi.spyOn(records, "listRecordHistory").mockResolvedValue({ items: [] });
  open(renderHistory());
  expect(await screen.findByText("No recorded changes.")).toBeInTheDocument();
});
