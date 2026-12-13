import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
import { settingsQuery } from "../system/queries";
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
async function acceptedBatch(_method: string, _path: string, options?: http.RequestOptions) {
  const { requests } = options?.body as { requests: records.BatchRequest[] };
  return { results: requests.map(({ method, url, body }, index) => ({
    status: method === "POST" ? 201 : 200, eventId: `event-${index}`,
    body: { id: method === "POST" ? body.id ?? `generated-${index}` : decodeURIComponent(url.slice(url.lastIndexOf("/") + 1)) },
  })) };
}
const settings = (maxRequests: number, maxBodyBytes = 1 << 20) =>
  ({ batch: { enabled: true, maxRequests, maxBodyBytes, timeoutMs: 30000 } }) as system.RuntimeSettings;
beforeEach(() => {
  setLanguage("en");
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} unobserve() {} });
  vi.spyOn(collections, "listCollections").mockResolvedValue({ collections: {} } as collections.CollectionCatalog);
  vi.spyOn(system, "getSettings").mockResolvedValue(settings(2));
  vi.spyOn(records, "listRecords").mockResolvedValue({ items: [] });
  send = vi.spyOn(http, "request").mockImplementation(acceptedBatch);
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

function show(at = "/") {
  const router = createMemoryRouter([
    { path: "/", element: <RecordsView key="posts" collection={posts} /> },
    { path: "/comments", element: <RecordsView key="comments" collection={{ ...posts, id: "comments", name: "comments" }} /> },
  ], { initialEntries: [at] });
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  return router;
}

async function pick(file: File) {
  fireEvent.change(await screen.findByLabelText("Import"), { target: { files: [file] } });
  return screen.findByRole("dialog", { name: "Import records into posts" });
}

async function open(file: File) {
  show();
  return pick(file);
}

const batches = () => send.mock.calls.filter(([, path]) => path === "/api/v1/collections/batch").map(([, , options]) => {
  expect(options?.query).toEqual({ fields: "id" });
  return (options?.body as { requests: records.BatchRequest[] }).requests;
});

it("imports a UTF-16 Windows JSON file without changing the record text", async () => {
  const json = '\ufeff[{"title":"가나다"}]';
  const bytes = new Uint8Array(json.length * 2);
  const view = new DataView(bytes.buffer);
  for (let i = 0; i < json.length; i++) view.setUint16(i * 2, json.charCodeAt(i), true);
  const dialog = await open(new File([bytes], "windows.json"));
  await within(dialog).findByText(/Sent in 1 batch/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 1 record" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(batches()[0][0].body).toEqual({ title: "가나다" });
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

it("keeps the open editor and its unsaved changes when an upsert changes the ETag", async () => {
  client.setQueryData(["session"], { administrator: { id: "import-editor" } });
  const get = vi.spyOn(records, "getRecord")
    .mockResolvedValueOnce({ record: { id: ids[0], title: "stored title" }, etag: '"1"' })
    .mockResolvedValue({ record: { id: ids[0], title: "post 1" }, etag: '"2"' });
  vi.spyOn(records, "listRecordFiles").mockResolvedValue([]);
  show(`/?record=${ids[0]}`);
  const title = await screen.findByDisplayValue("stored title");
  fireEvent.change(title, { target: { value: "unsaved title" } });
  const dialog = within(await pick(await exportFile()));
  fireEvent.change(dialog.getByRole("combobox", { name: "Mode" }), { target: { value: "upsert" } });
  await dialog.findByText(/Sent in 3 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Import records into posts" })).toBeNull());
  expect(get).toHaveBeenCalledTimes(1);
  expect(client.getQueryState(["records", "posts", "one", ids[0]])?.isInvalidated).toBe(false);
  expect(screen.getByDisplayValue("unsaved title")).toBe(title);
});

it("reports a refused chunk and resumes from its first row", async () => {
  send.mockImplementationOnce(acceptedBatch).mockRejectedValueOnce(new ApiError(422, "validation_failed", "Record input is invalid", { title: ["required"] }));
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

it("stops after a successful HTTP response that lacks the expected results", async () => {
  send.mockResolvedValueOnce({ results: [] });
  const dialog = within(await open(await exportFile()));
  await dialog.findByText(/Sent in 3 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByText("Could not confirm whether rows 1–2 were saved.");
  expect(dialog.queryByRole("button", { name: /Skip rows/ })).toBeNull();
  expect(batches()).toHaveLength(1);
});

it("does not resend unconfirmed creates after their receipt expires", async () => {
  send.mockRejectedValueOnce(new ApiError(0, "network_error", "Connection closed"));
  const dialog = within(await open(new File(['[{"title":"one"}]'], "one.json", { type: "application/json" })));
  await dialog.findByText(/Sent in 1 batch/);
  const submit = dialog.getByRole("button", { name: "Import 1 record" });
  fireEvent.click(submit);
  await dialog.findByText(/Retry here to reuse the same request keys/);
  vi.spyOn(Date, "now").mockReturnValue(Date.now() + 24 * 60 * 60 * 1000);
  fireEvent.click(submit);
  await dialog.findByText(/24-hour retry window has expired/);
  expect(submit).toBeDisabled();
  expect(batches()).toHaveLength(1);
});

it("rechecks the list after a lost response and only retries with the same keys", async () => {
  send.mockRejectedValueOnce(new ApiError(0, "network_error", "Connection closed"))
    .mockRejectedValueOnce(new ApiError(422, "validation_failed", "Record input is invalid"));
  const dialog = await open(await exportFile());
  await within(dialog).findByText(/Sent in 3 batches/);
  const lists = vi.mocked(records.listRecords).mock.calls.length;
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await within(dialog).findByText("Could not confirm whether rows 1–2 were saved.");
  expect(within(dialog).getByText(/Retry here to reuse the same request keys/)).toBeTruthy();
  expect(within(dialog).queryByRole("button", { name: /Skip rows/ })).toBeNull();
  expect(within(dialog).getByRole("combobox", { name: "Mode" })).toBeDisabled();
  expect(within(dialog).getByRole("spinbutton", { name: "Start at row" })).toBeDisabled();
  await waitFor(() => expect(vi.mocked(records.listRecords).mock.calls.length).toBeGreaterThan(lists));
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  // A subsequent refusal does not settle the earlier request whose response was lost.
  await within(dialog).findByText("Check the entered values.");
  expect(within(dialog).getByText("Could not confirm whether rows 1–2 were saved.")).toBeTruthy();
  expect(within(dialog).queryByRole("button", { name: /Skip rows/ })).toBeNull();
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(batches()[1]).toEqual(batches()[0]);
  expect(batches()[2]).toEqual(batches()[0]);
  expect(toasts.toast).toHaveBeenCalledWith("5 records imported.");
});

it("drops a resolved refusal before reporting the next one", async () => {
  const conflict = new ApiError(409, "record_id_conflict", "Record id already exists");
  send.mockRejectedValueOnce(conflict).mockImplementationOnce(acceptedBatch).mockRejectedValueOnce(conflict);
  const dialog = await open(await exportFile());
  await within(dialog).findByText(/Sent in 3 batches/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await within(dialog).findByText("Rows 1–2 were refused; none of them were saved.");
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  await within(dialog).findByText("Rows 3–4 were refused; none of them were saved.");
  const report = within(dialog).getByRole("region", { name: "Refused batches" });
  expect(within(report).getAllByRole("listitem")).toHaveLength(1);
  expect(report.textContent).toContain("Rows 3–4:");
});

it("removes a resolved refusal while the next batch is still running", async () => {
  let finish!: () => void;
  const inFlight = new Promise<void>((resolve) => { finish = resolve; });
  send.mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Duplicate id"))
    .mockImplementationOnce(acceptedBatch).mockImplementationOnce(async (...args) => { await inFlight; return acceptedBatch(...args); });
  const dialog = within(await open(await exportFile()));
  await dialog.findByText(/Sent in 3 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByText("Rows 1–2 were refused; none of them were saved.");
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByText("Processed through row 2 of 5");
  expect(dialog.queryByRole("region", { name: "Refused batches" })).toBeNull();
  expect(dialog.getByRole("button", { name: "Refresh batch limits" })).toBeDisabled();
  await act(async () => { finish(); });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

it("finishes an unconfirmed batch before sending new rows when the request limit grows", async () => {
  send.mockRejectedValueOnce(new ApiError(0, "network_error", "Connection closed"))
    .mockImplementationOnce(acceptedBatch)
    .mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Duplicate id"));
  const dialog = within(await open(await exportFile()));
  await dialog.findByText(/Sent in 3 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByText("Could not confirm whether rows 1–2 were saved.");
  let refresh!: (value: system.RuntimeSettings) => void;
  vi.mocked(system.getSettings).mockReturnValueOnce(new Promise((resolve) => { refresh = resolve; }));
  fireEvent.click(dialog.getByRole("button", { name: "Refresh batch limits" }));
  await waitFor(() => expect(dialog.getByRole("button", { name: "Import 5 records" })).toBeDisabled());
  await act(async () => { refresh(settings(3)); });
  await dialog.findByText(/Sent in 2 batches of at most 3 records/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByRole("button", { name: "Skip rows 3–5" });
  expect(batches()[1]).toEqual(batches()[0]);
  expect(batches()[2].map((request) => request.body.id)).toEqual(ids.slice(2));
});

it("keeps all unconfirmed rows after a smaller refusal and only removes confirmed rows on stop", async () => {
  vi.mocked(system.getSettings).mockResolvedValue(settings(4));
  let finish!: () => void;
  const inFlight = new Promise<void>((resolve) => { finish = resolve; });
  send.mockRejectedValueOnce(new ApiError(0, "network_error", "Connection closed"))
    .mockRejectedValueOnce(new ApiError(422, "validation_failed", "Bad row"))
    .mockImplementationOnce(async (...args) => { await inFlight; return acceptedBatch(...args); });
  const dialog = within(await open(await exportFile()));
  await dialog.findByText(/Sent in 2 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByText("Could not confirm whether rows 1–4 were saved.");
  act(() => { client.setQueryData(settingsQuery.queryKey, settings(2)); });
  await dialog.findByText(/Sent in 3 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  await dialog.findByText("Check the entered values.");
  expect(dialog.getByText("Could not confirm whether rows 1–4 were saved.")).toBeTruthy();
  expect(dialog.queryByRole("button", { name: /Skip rows/ })).toBeNull();
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  fireEvent.click(await dialog.findByRole("button", { name: "Stop" }));
  await act(async () => { finish(); });
  await dialog.findByText("Stopped. Import from row 3 to continue.");
  expect(dialog.getByText("Could not confirm whether rows 3–4 were saved.")).toBeTruthy();
  expect(batches().map((chunk) => chunk.length)).toEqual([4, 2, 2]);
  fireEvent.click(dialog.getByRole("button", { name: "Import from row 3" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(batches()[3]).toEqual(batches()[0].slice(2));
  expect(toasts.toast).toHaveBeenCalledWith("5 records imported.");
});

it("does not apply a reduced body limit to rows already saved", async () => {
  send.mockImplementationOnce(acceptedBatch).mockRejectedValueOnce(new ApiError(422, "validation_failed", "Bad row"));
  const rows = [{ title: "x".repeat(2048) }, { title: "second" }, { title: "third" }];
  const dialog = within(await open(new File([JSON.stringify(rows)], "items.json")));
  await dialog.findByText(/Sent in 2 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 3 records" }));
  await dialog.findByText("Rows 3–3 were refused; none of them were saved.");
  act(() => { client.setQueryData(settingsQuery.queryKey, settings(2, 1024)); });
  await dialog.findByText(/Sent in 1 batch of at most 2 records and 1\.0 KB/);
  fireEvent.click(dialog.getByRole("button", { name: "Import from row 3" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(batches()[2]).toEqual(batches()[1]);
});

it("can skip a refused row that no longer fits, but cannot send it again", async () => {
  send.mockRejectedValueOnce(new ApiError(422, "validation_failed", "Bad row"));
  const rows = [{ title: "x".repeat(2048) }, { title: "second" }, { title: "third" }];
  const dialog = within(await open(new File([JSON.stringify(rows)], "items.json")));
  await dialog.findByText(/Sent in 2 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 3 records" }));
  await dialog.findByText("Rows 1–2 were refused; none of them were saved.");
  vi.mocked(system.getSettings).mockResolvedValue(settings(2, 1024));
  fireEvent.click(dialog.getByRole("button", { name: "Refresh batch limits" }));
  await dialog.findByText("Row 1: Larger than the batch request limit (1.0 KB).");
  expect(dialog.getByRole("button", { name: "Import 3 records" })).toBeDisabled();
  fireEvent.click(dialog.getByRole("button", { name: "Skip rows 1–2" }));
  await dialog.findByText("Done. 2 skipped rows were not saved.");
  expect(dialog.queryByText(/Larger than the batch/)).toBeNull();
  expect(batches()[1].map((request) => request.body)).toEqual(rows.slice(2));
  expect(dialog.getByRole("button", { name: "Download skipped rows (2)" })).toBeEnabled();
});

it("blocks skipping into an oversized row and refuses to use cached settings after a failed refresh", async () => {
  send.mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Duplicate id"));
  const rows = [{ title: "first" }, { title: "second" }, { title: "x".repeat(2048) }];
  const dialog = within(await open(new File([JSON.stringify(rows)], "items.json")));
  await dialog.findByText(/Sent in 2 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 3 records" }));
  const skip = await dialog.findByRole("button", { name: "Skip rows 1–2" });
  const retry = dialog.getByRole("button", { name: "Import 3 records" });
  const refresh = dialog.getByRole("button", { name: "Refresh batch limits" });
  vi.mocked(system.getSettings).mockRejectedValueOnce(new ApiError(422, "validation_failed", "Bad settings"))
    .mockResolvedValueOnce(settings(2, 1024));
  fireEvent.click(refresh);
  await dialog.findByText("Check the entered values.");
  expect(skip).toBeDisabled();
  expect(retry).toBeDisabled();
  fireEvent.click(refresh);
  await dialog.findByText("Row 3: Larger than the batch request limit (1.0 KB).");
  expect(skip).toBeDisabled();
  expect(retry).toBeDisabled();
  expect(batches()).toHaveLength(1);
});

it("finishes without sending another request when the oversized refusal is the last batch", async () => {
  send.mockRejectedValueOnce(new ApiError(422, "validation_failed", "Bad row"));
  const dialog = within(await open(new File([JSON.stringify([{ title: "x".repeat(2048) }])], "one.json")));
  await dialog.findByText(/Sent in 1 batch/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 1 record" }));
  await dialog.findByText("Rows 1–1 were refused; none of them were saved.");
  vi.mocked(system.getSettings).mockResolvedValue(settings(2, 1024));
  fireEvent.click(dialog.getByRole("button", { name: "Refresh batch limits" }));
  await dialog.findByText(/Row 1: Larger than the batch/);
  fireEvent.click(dialog.getByRole("button", { name: "Skip rows 1–1" }));
  await dialog.findByText("Done. 1 skipped row was not saved.");
  expect(dialog.queryByText(/Larger than the batch/)).toBeNull();
  expect(dialog.getByRole("button", { name: "Download skipped rows (1)" })).toBeEnabled();
  expect(batches()).toHaveLength(1);
});

it("settles only the lost batch when a later row is too large, then resumes with refreshed limits", async () => {
  send.mockRejectedValueOnce(new ApiError(0, "network_error", "Connection closed"));
  const rows = [{ title: "one" }, { title: "two" }, { title: "three" }, { title: "x".repeat(2048) }];
  const dialog = within(await open(new File([JSON.stringify(rows)], "items.json")));
  await dialog.findByText(/Sent in 2 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 4 records" }));
  await dialog.findByText("Could not confirm whether rows 1–2 were saved.");
  vi.mocked(system.getSettings).mockResolvedValueOnce(settings(1, 1024));
  fireEvent.click(dialog.getByRole("button", { name: "Refresh batch limits" }));
  await dialog.findByText(/Retry will send only rows 1–2 and then stop/);
  fireEvent.click(dialog.getByRole("button", { name: "Retry rows 1–2" }));
  await dialog.findByText("Stopped. Import from row 3 to continue.");
  expect(dialog.queryByRole("region", { name: "Unconfirmed batch" })).toBeNull();
  expect(dialog.getByText("Row 4: Larger than the batch request limit (1.0 KB).")).toBeTruthy();
  expect(dialog.getByRole("button", { name: "Import from row 3" })).toBeDisabled();
  expect(batches().slice(1)).toEqual([batches()[0].slice(0, 1), batches()[0].slice(1)]);
  fireEvent.click(dialog.getByRole("button", { name: "Refresh batch limits" }));
  await dialog.findByText(/Sent in 1 batch of at most 2 records/);
  fireEvent.click(dialog.getByRole("button", { name: "Import from row 3" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(batches()[3].map((request) => request.body)).toEqual(rows.slice(2));
  expect(toasts.toast).toHaveBeenCalledWith("4 records imported.");
});

it("never replays or skips an oversized row inside the unconfirmed batch", async () => {
  send.mockRejectedValueOnce(new ApiError(0, "network_error", "Connection closed"));
  const rows = [{ title: "first" }, { title: "x".repeat(2048) }, { title: "third" }];
  const dialog = within(await open(new File([JSON.stringify(rows)], "items.json")));
  await dialog.findByText(/Sent in 2 batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 3 records" }));
  await dialog.findByText("Could not confirm whether rows 1–2 were saved.");
  vi.mocked(system.getSettings).mockResolvedValue(settings(1, 1024));
  fireEvent.click(dialog.getByRole("button", { name: "Refresh batch limits" }));
  await dialog.findByText("Row 2: Larger than the batch request limit (1.0 KB).");
  expect(dialog.getByRole("button", { name: "Import 3 records" })).toBeDisabled();
  expect(dialog.queryByRole("button", { name: /Skip rows|Retry rows/ })).toBeNull();
  expect(batches()).toHaveLength(1);
});

it.each([2, 3])("reports skipped rows after switching collections with a batch of %i in flight", async (maxRequests) => {
  vi.mocked(system.getSettings).mockResolvedValue(settings(maxRequests));
  let finish!: () => void;
  const inFlight = new Promise<void>((resolve) => { finish = resolve; });
  send.mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Duplicate id")).mockImplementationOnce(async (...args) => { await inFlight; return acceptedBatch(...args); });
  const router = show();
  const dialog = within(await pick(await exportFile()));
  await dialog.findByText(/Sent in .* batches/);
  fireEvent.click(dialog.getByRole("button", { name: "Import 5 records" }));
  fireEvent.click(await dialog.findByRole("button", { name: `Skip rows 1–${maxRequests}` }));
  await waitFor(() => expect(batches()).toHaveLength(2));
  await act(async () => { await router.navigate("/comments"); });
  expect(screen.queryByRole("dialog")).toBeNull();
  await act(async () => { finish(); });
  const summary = maxRequests === 2
    ? "posts: 2 records imported. Skipped rows: 1–2. Stopped. Import from row 5 to continue."
    : "Import into posts finished. 2 records imported. Skipped rows: 1–3.";
  await waitFor(() => expect(toasts.toast).toHaveBeenCalledWith(summary, "danger"));
  expect(batches()).toHaveLength(2);
});

it("can skip a refused chunk, carry on, and download the skipped rows in export format", async () => {
  const save = vi.spyOn(download, "downloadBlob").mockImplementation(() => {});
  send.mockImplementationOnce(acceptedBatch).mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Record id already exists"));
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

it("never offers a truncated export of the skipped rows", async () => {
  const save = vi.spyOn(download, "downloadBlob").mockImplementation(() => {});
  send.mockRejectedValueOnce(new ApiError(409, "record_id_conflict", "Record id already exists"));
  const dialog = await open(await exportFile());
  await within(dialog).findByText(/Sent in 3 batches/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Import 5 records" }));
  fireEvent.click(await within(dialog).findByRole("button", { name: "Skip rows 1–2" }));
  const button = await within(dialog).findByRole("button", { name: "Download skipped rows (2)" });
  vi.spyOn(RecordExport.prototype, "append").mockReturnValueOnce(false);
  fireEvent.click(button);
  expect(save).not.toHaveBeenCalled();
  expect(toasts.toast).toHaveBeenCalledWith(expect.stringContaining("Skipped rows exceed"), "danger");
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
