import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Collection } from "../api/collections";
import * as collections from "../api/collections";
import * as http from "../api/http";
import { ApiError } from "../api/http";
import * as records from "../api/records";
import * as system from "../api/system";
import * as download from "../app/download";
import * as toasts from "../components/Toast";
import { setLanguage } from "../i18n";
import { RecordExport } from "./bulk";
import { RecordsView } from "./RecordsView";

const posts = {
  id: "c", name: "posts", type: "base", tableName: "posts", createdAt: "",
  fields: [
    { id: "title", name: "title", type: "text" },
    { id: "views", name: "views", type: "bigint" },
    { id: "cover", name: "cover", type: "file" },
  ],
} as unknown as Collection;
const ids = ["01", "02", "03", "04", "05"].map((n) => `019551d0-e9c0-7000-8000-0000000000${n}`);

let client: QueryClient;
let send: ReturnType<typeof vi.fn<typeof http.request>>;
beforeEach(() => {
  setLanguage("en");
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} unobserve() {} });
  vi.spyOn(collections, "listCollections").mockResolvedValue({ collections: {} } as collections.CollectionCatalog);
  vi.spyOn(system, "getSettings").mockResolvedValue({ batch: { enabled: true, maxRequests: 2, maxBodyBytes: 1 << 20, timeoutMs: 30000 } } as system.RuntimeSettings);
  vi.spyOn(records, "listRecords").mockResolvedValue({ items: [] });
  send = vi.spyOn(http, "request").mockResolvedValue({ results: [] });
  vi.spyOn(toasts, "toast").mockImplementation(() => {});
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
});
afterEach(() => { cleanup(); client.clear(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

/** A file exactly as Export writes it, from rows the server sent. */
async function exportFile(): Promise<File> {
  const file = new RecordExport();
  file.append(http.parseJson(`[${ids.map((id, index) =>
    `{"id":"${id}","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","title":"post ${index + 1}","views":"9007199254740993${index}"}`).join(",")}]`) as records.RecordData[]);
  return new File([await file.blob().text()], "posts.json", { type: "application/json" });
}

async function open(file: File) {
  const router = createMemoryRouter([{ path: "*", element: <RecordsView collection={posts} /> }]);
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  fireEvent.change(await screen.findByLabelText("Import"), { target: { files: [file] } });
  return screen.findByRole("dialog", { name: "Import records into posts" });
}

const batches = () => send.mock.calls.filter(([, path]) => path === "/api/v1/collections/batch").map(([, , options]) => {
  expect(options?.query).toEqual({ fields: "id" });
  return (options?.body as { requests: records.BatchRequest[] }).requests;
});

it("imports an export in chunks of the batch limit, keeping ids and exact numbers, then reloads the list", async () => {
  const dialog = await open(await exportFile());
  expect(within(dialog).getByText("posts.json: 5 records, 5 with an id.")).toBeTruthy();
  expect(within(dialog).getByText("Set by the server: created_at, updated_at")).toBeTruthy();
  expect(within(dialog).getByText(/Files are not imported in this version/)).toBeTruthy();
  await within(dialog).findByText("Sent in 3 batches of at most 2 records and 1.0 MB.");
  const lists = vi.mocked(records.listRecords).mock.calls.length;
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  const sent = batches();
  expect(sent.map((chunk) => chunk.length)).toEqual([2, 2, 1]);
  expect(sent[0][0]).toEqual({
    method: "POST", url: "/api/v1/collections/posts/records",
    body: { id: ids[0], title: "post 1", views: "90071992547409930" },
    headers: { "Idempotency-Key": expect.stringMatching(/^pgbase-import-[0-9a-f]{32}-0$/) },
  });
  expect(http.stringifyJson(sent[2][0].body)).toContain('"views":"90071992547409934"');
  expect(toasts.toast).toHaveBeenCalledWith("5 records imported.");
  await waitFor(() => expect(vi.mocked(records.listRecords).mock.calls.length).toBeGreaterThan(lists));
});

it("upserts by id with PUT", async () => {
  const dialog = await open(await exportFile());
  fireEvent.change(within(dialog).getByRole("combobox", { name: "Mode" }), { target: { value: "upsert" } });
  await within(dialog).findByText(/Sent in 3 batches/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await waitFor(() => expect(batches()).toHaveLength(3));
  expect(batches()[1][1]).toEqual({ method: "PUT", url: `/api/v1/collections/posts/records/${ids[3]}`, body: { title: "post 4", views: "90071992547409933" } });
});

it("reports a refused chunk and resumes from its first row", async () => {
  send.mockResolvedValueOnce({ results: [] }).mockRejectedValueOnce(new ApiError(422, "validation_failed", "Record input is invalid", { title: ["required"] }));
  const dialog = await open(await exportFile());
  await within(dialog).findByText(/Sent in 3 batches/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  const task = await within(dialog).findByRole("region", { name: "Importing records" });
  await within(task).findByText("Rows 3–4 were refused; none of them were saved.");
  const report = within(dialog).getByRole("region", { name: "Refused batches" });
  expect(report.textContent).toContain("Rows 3–4: Check the entered values. title: Required.");
  expect(within(dialog).getByRole("spinbutton", { name: "Start at row" })).toHaveValue(3);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import from row 3" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  const sent = batches();
  expect(sent.map((chunk) => chunk[0].body.id)).toEqual([ids[0], ids[2], ids[2], ids[4]]);
  // A resent create keeps its Idempotency-Key, so a chunk whose response was lost replays instead of duplicating.
  expect(sent[2][0].headers).toEqual(sent[1][0].headers);
  // Rows saved by both runs.
  expect(toasts.toast).toHaveBeenCalledWith("5 records imported.");
});

it("can skip a refused chunk, carry on, and download the skipped rows in export format", async () => {
  const save = vi.spyOn(download, "downloadBlob").mockImplementation(() => {});
  send.mockResolvedValueOnce({ results: [] }).mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Record id already exists"));
  const dialog = await open(await exportFile());
  await within(dialog).findByText(/Sent in 3 batches/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  fireEvent.click(await within(dialog).findByRole("button", { name: "Skip rows 3–4" }));
  await within(dialog).findByText("Done. 2 skipped rows were not saved.");
  expect(batches().map((chunk) => chunk[0].body.id)).toEqual([ids[0], ids[2], ids[4]]);
  expect(within(dialog).getByRole("region", { name: "Refused batches" }).textContent).toContain("Rows 3–4 (skipped):");
  fireEvent.click(within(dialog).getByRole("button", { name: "Download skipped rows (2)" }));
  const [name, blob] = save.mock.calls[0];
  expect(name).toBe("posts-skipped.json");
  const rows = http.parseJsonLossless(await (blob as Blob).text()) as records.RecordData[];
  expect(rows.map((row) => [row.id, row.created_at, row.views])).toEqual([[ids[2], "2026-01-01T00:00:00Z", "90071992547409932"], [ids[3], "2026-01-01T00:00:00Z", "90071992547409933"]]);
});

it("rejects a file that does not match the schema before sending anything", async () => {
  const file = new File([`[{"id":"${ids[0]}","title":"ok","views":12,"cover":["f"]},{"id":"${ids[0]}","subtitle":"x"}]`], "bad.json");
  const dialog = await open(file);
  expect(within(dialog).getByText("3 problems found. Nothing is sent until the file is fixed.")).toBeTruthy();
  expect(within(dialog).getByText("Row 1, views: Does not match the field type (bigint). Big integers and decimals are quoted strings.")).toBeTruthy();
  expect(within(dialog).getByText("Row 2, id: This id appears earlier in the file.")).toBeTruthy();
  expect(within(dialog).getByText("Row 2, subtitle: No such field in this collection.")).toBeTruthy();
  expect(within(dialog).getByText("File fields (not imported in this version): cover")).toBeTruthy();
  expect(within(dialog).getByRole("button", { name: "Import 2 records" })).toBeDisabled();
  expect(batches()).toHaveLength(0);
});

it("explains that batches must be on and blocks upserts without ids", async () => {
  vi.mocked(system.getSettings).mockResolvedValue({ batch: { enabled: false, maxRequests: 50, maxBodyBytes: 1 << 20, timeoutMs: 30000 } } as system.RuntimeSettings);
  const dialog = await open(new File([`[{"title":"no id"}]`], "new.json"));
  await within(dialog).findByText(/Batch requests are turned off in Settings/);
  fireEvent.change(within(dialog).getByRole("combobox", { name: "Mode" }), { target: { value: "upsert" } });
  expect(within(dialog).getByText("Row 1: No id: upsert matches records by id.")).toBeTruthy();
  expect(within(dialog).getByRole("button", { name: "Import 1 record" })).toBeDisabled();
});

it("is not offered for view collections", async () => {
  const router = createMemoryRouter([{ path: "*", element: <RecordsView collection={{ ...posts, type: "view" }} /> }]);
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  await screen.findByRole("button", { name: /Export/ });
  expect(screen.queryByLabelText("Import")).toBeNull();
});

it("keeps one report entry for a chunk refused again on retry", async () => {
  const conflict = new ApiError(409, "record_id_conflict", "Record id already exists");
  send.mockRejectedValueOnce(conflict).mockRejectedValueOnce(conflict);
  const dialog = await open(await exportFile());
  await within(dialog).findByText(/Sent in 3 batches/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await within(dialog).findByText("Rows 1–2 were refused; none of them were saved.");
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await waitFor(() => expect(batches()).toHaveLength(2));
  await within(dialog).findByText("Rows 1–2 were refused; none of them were saved.");
  expect(within(within(dialog).getByRole("region", { name: "Refused batches" })).getAllByRole("listitem")).toHaveLength(1);
});
