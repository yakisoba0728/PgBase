import { createMemoryRouter, RouterProvider } from "react-router";
import { act, fireEvent, render, screen, waitFor, within, cleanup } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, stringifyJson } from "../api/http";
import { untrackOperation } from "../app/operations";
import * as toasts from "../components/Toast";
import { setLanguage } from "../i18n";
import { Undecided } from "../schema/apply";
import { SchemaImport } from "./SchemaImport";
import { readPending, writePending, type PendingImport } from "./model";
import { runImport } from "./queries";

const api = vi.hoisted(() => ({ apply: vi.fn(), status: vi.fn(), preview: vi.fn(), catalog: vi.fn() }));
vi.mock("../api/schema", async (original) => ({
  ...(await original<typeof import("../api/schema")>()),
  applySchemaImport: api.apply,
  previewSchemaImport: api.preview,
  getSchemaImportOperation: api.status,
}));
vi.mock("../app/operations", () => ({ trackOperation: vi.fn(), untrackOperation: vi.fn(), watchOperation: () => () => {} }));
vi.mock("../collections/queries", () => ({ collectionsQuery: { queryKey: ["collections"], queryFn: api.catalog }, catalogChanged: vi.fn() }));

const pending: PendingImport = {
  identity: { operationId: "00000000-0000-4000-8000-000000000001", idempotencyKey: "import-recovery-test-key" },
  document: { format: "pgbase.schema/v1", collections: [{ name: "posts", userAccess: true, rules: null }] },
  baseVersion: 1,
  checksum: "preview-checksum",
};
let client: QueryClient;
beforeEach(() => {
  vi.clearAllMocks();
  api.catalog.mockReset().mockResolvedValue({ version: 1, collections: {} });
  vi.spyOn(toasts, "toast").mockImplementation(() => {});
  sessionStorage.clear();
  setLanguage("en");
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
});
afterEach(() => { cleanup(); client.clear(); vi.restoreAllMocks(); vi.useRealTimers(); });

function renderImport() {
  render(<QueryClientProvider client={client}><RouterProvider router={createMemoryRouter([{ path: "*", element: <SchemaImport /> }])} /></QueryClientProvider>);
}

function restore() {
  writePending(pending);
  renderImport();
}

describe("schema import recovery", () => {
  it.each([
    new ApiError(502, "invalid_response", "proxy"),
    new ApiError(429, "busy", "resend refused"),
    new ApiError(409, "idempotency_in_progress", "still running"),
    new ApiError(408, "invalid_response", "timeout"),
    new ApiError(200, "invalid_response", "truncated JSON"),
    new TypeError("response body read failed"),
  ])("keeps the identity after an uncertain response: %s", async (error) => {
    api.apply.mockRejectedValueOnce(error).mockResolvedValueOnce({ operationId: pending.identity.operationId, status: "committed", version: 2 });
    restore();
    await screen.findByRole("button", { name: /Check again/i });
    expect(readPending()).toEqual(pending);
    expect(screen.getByRole("textbox", { name: "Document to import" })).toBeDisabled();
    expect(screen.getByLabelText("Load file")).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: /Check again/i }));
    await waitFor(() => expect(api.apply).toHaveBeenCalledTimes(2));
    expect(api.apply.mock.calls[1]).toEqual(api.apply.mock.calls[0]);
    await waitFor(() => expect(readPending()).toBeNull());
    await waitFor(() => expect(screen.getByRole("textbox", { name: "Document to import" })).toBeEnabled());
  });

  it("preserves a restored identity when a resend is definitively refused", async () => {
    api.apply.mockRejectedValueOnce(new ApiError(400, "invalid_request", "rejected"));
    restore();
    await waitFor(() => expect(api.apply).toHaveBeenCalledOnce());
    await waitFor(() => expect(readPending()).toEqual(pending));
  });

  it("releases a conflicting resend only after the same operation is confirmed failed", async () => {
    api.apply.mockRejectedValueOnce(new ApiError(409, "schema_conflict", "conflict"));
    api.status.mockResolvedValueOnce({ operationId: pending.identity.operationId, status: "failed" });
    restore();
    await waitFor(() => expect(screen.getByRole("textbox", { name: "Document to import" })).toBeEnabled());
    expect(api.status).toHaveBeenCalledWith(pending.identity.operationId);
    expect(untrackOperation).toHaveBeenCalledWith(pending.identity.operationId);
    expect(readPending()).toBeNull();
    expect(toasts.toast).toHaveBeenCalledWith(expect.stringContaining("The import failed and was rolled back."), "danger");
  });

  it.each(["running", "unknown", "committed", "unavailable", "mismatched"])("keeps a conflicting resend locked when the receipt is %s", async (status) => {
    api.apply.mockRejectedValueOnce(new ApiError(409, "schema_conflict", "conflict"));
    if (status === "unavailable") api.status.mockRejectedValueOnce(new ApiError(404, "not_found", "missing"));
    else if (status === "mismatched") api.status.mockResolvedValueOnce({ operationId: "another-operation", status: "failed" });
    else api.status.mockResolvedValueOnce({ operationId: pending.identity.operationId, status });
    restore();
    await screen.findByRole("button", { name: /Check again/i });
    expect(api.status).toHaveBeenCalledWith(pending.identity.operationId);
    expect(untrackOperation).not.toHaveBeenCalled();
    expect(readPending()).toEqual(pending);
    expect(screen.getByRole("textbox", { name: "Document to import" })).toBeDisabled();
  });

  it("rejects a failed receipt instead of reporting success", async () => {
    api.apply.mockResolvedValueOnce({ operationId: pending.identity.operationId, status: "failed", failureCode: "rejected" });
    await expect(runImport(pending)).rejects.toMatchObject({ code: "schema_operation_failed" });
  });

  it("keeps an accepted apply undecided when its status read fails", async () => {
    vi.useFakeTimers();
    api.apply.mockResolvedValueOnce({ operationId: pending.identity.operationId, status: "running" });
    api.status.mockRejectedValueOnce(new ApiError(404, "not_found", "status unavailable"));
    const outcome = runImport(pending).catch((error: unknown) => error);
    await vi.advanceTimersByTimeAsync(1000);
    const error = await outcome;
    expect(error).toBeInstanceOf(Undecided);
    expect(error).toMatchObject({ operationId: pending.identity.operationId });
  });
});

it("applies a valid metadata-only preview with no physical sections", async () => {
  api.catalog.mockRejectedValueOnce(new Error("offline"));
  api.preview.mockResolvedValue({ document: pending.document, changes: [], checksum: "c", policyChecksum: "p", baseVersion: 1 });
  api.apply.mockResolvedValue({ operationId: pending.identity.operationId, status: "committed", version: 2 });
  renderImport();
  fireEvent.change(screen.getByRole("textbox", { name: "Document to import" }), { target: { value: JSON.stringify(pending.document) } });
  fireEvent.click(screen.getByRole("button", { name: "Preview" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled());
  fireEvent.click(screen.getByRole("button", { name: "Apply" }));
  await waitFor(() => expect(api.apply).toHaveBeenCalled());
});
it("does not let a delayed file read overwrite newer typed JSON", async () => {
  let finish!: (value: ArrayBuffer) => void;
  renderImport();
  fireEvent.change(screen.getByLabelText("Load file"), { target: { files: [{ arrayBuffer: () => new Promise<ArrayBuffer>((resolve) => { finish = resolve; }) }] } });
  const editor = screen.getByRole("textbox", { name: "Document to import" });
  fireEvent.change(editor, { target: { value: "newer JSON" } });
  await act(async () => { finish(new TextEncoder().encode("old file").buffer); });
  expect(editor).toHaveValue("newer JSON");
});

describe("schema document input", () => {
  const json = '{"format":"pgbase.schema/v1",\r\n"collections":[{"name":"posts","fields":[{"name":"amount","type":"numeric","help":"금액","default":9007199254740993}]}]}';
  const editor = () => screen.getByRole("textbox", { name: "Document to import" });
  const preview = () => screen.getByRole("button", { name: "Preview" });
  const apply = () => screen.getByRole("button", { name: "Apply" });
  const choose = (file: Pick<File, "arrayBuffer">) => fireEvent.change(screen.getByLabelText("Load file"), { target: { files: [file] } });
  const type = (value: string) => fireEvent.change(editor(), { target: { value } });

  beforeEach(() => {
    api.preview.mockImplementation(async (document: PendingImport["document"]) => ({ document, changes: [], checksum: "c", policyChecksum: "p", baseVersion: 1 }));
    api.apply.mockResolvedValue({ operationId: pending.identity.operationId, status: "committed", version: 2 });
  });

  it.each(["utf-8", "utf-16le", "utf-16be"])("previews a Windows %s file with its original text and exact numbers", async (encoding) => {
    const source = "\ufeff" + json;
    const bytes = encoding === "utf-8" ? new TextEncoder().encode(source) : new Uint8Array(source.length * 2);
    if (encoding !== "utf-8") {
      const view = new DataView(bytes.buffer);
      for (let i = 0; i < source.length; i++) view.setUint16(i * 2, source.charCodeAt(i), encoding === "utf-16le");
    }
    renderImport();
    choose(new File([bytes], "schema.json"));
    await waitFor(() => expect(editor()).toHaveValue(json.replace("\r\n", "\n")));
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    expect(stringifyJson(api.preview.mock.calls[0][0])).toBe(json.replace("\r\n", ""));
    fireEvent.click(apply());
    await waitFor(() => expect(api.apply).toHaveBeenCalledOnce());
    expect(stringifyJson(api.apply.mock.calls[0][0].document)).toBe(json.replace("\r\n", ""));
  });

  it("reports invalid bytes without replacing text in the editor", async () => {
    renderImport();
    type(json);
    choose(new File([new Uint8Array([0x22, 0xff, 0x22])], "bad.json"));
    await waitFor(() => expect(toasts.toast).toHaveBeenCalledWith("Could not read the file.", "danger"));
    expect(editor()).toHaveValue(json.replace("\r\n", "\n"));
    expect(preview()).toBeEnabled();
    expect(api.preview).not.toHaveBeenCalled();
  });

  it("does not carry a parse or apply error into a different preview", async () => {
    api.apply.mockRejectedValueOnce(new ApiError(409, "schema_conflict", "changed"));
    renderImport();
    type("{");
    fireEvent.click(preview());
    await screen.findByText("Not valid JSON.");
    expect(api.preview).not.toHaveBeenCalled();
    type(json);
    expect(screen.queryByText("Not valid JSON.")).toBeNull();
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    fireEvent.click(apply());
    await screen.findByText("The import failed and was rolled back.");
    expect(api.status).not.toHaveBeenCalled();
    type(JSON.stringify(pending.document));
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    expect(screen.queryByText("The import failed and was rolled back.")).toBeNull();
  });

  it("blocks both preview shortcuts and the old apply while replacing a file, ignoring a superseded failure", async () => {
    let reject!: (reason: Error) => void;
    renderImport();
    type(json);
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    choose({ arrayBuffer: () => new Promise<ArrayBuffer>((_, fail) => { reject = fail; }) });
    expect(preview()).toBeDisabled();
    expect(apply()).toBeDisabled();
    fireEvent.keyDown(editor(), { key: "Enter", ctrlKey: true });
    fireEvent.keyDown(editor(), { key: "Enter", metaKey: true });
    choose(new File([JSON.stringify(pending.document)], "replacement.json"));
    await waitFor(() => expect(editor()).toHaveValue(JSON.stringify(pending.document)));
    await act(async () => { reject(new Error("old read failed")); });
    expect(toasts.toast).not.toHaveBeenCalled();
    expect(api.preview).toHaveBeenCalledOnce();
    expect(preview()).toBeEnabled();
    expect(apply()).toBeDisabled();
  });

  it("never enables a delayed preview for text edited while it was in flight", async () => {
    let finish!: () => void;
    api.preview.mockImplementationOnce(() => new Promise((resolve) => {
      finish = () => resolve({ document: pending.document, changes: [], checksum: "old", policyChecksum: "p", baseVersion: 1 });
    }));
    renderImport();
    type(JSON.stringify(pending.document));
    fireEvent.click(preview());
    await waitFor(() => expect(api.preview).toHaveBeenCalledOnce());
    type(json);
    fireEvent.keyDown(editor(), { key: "Enter", ctrlKey: true });
    await act(async () => { finish(); });
    await screen.findByText("The document changed after this preview. Preview again to apply.");
    expect(api.preview).toHaveBeenCalledOnce();
    expect(apply()).toBeDisabled();
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    fireEvent.click(apply());
    await waitFor(() => expect(api.apply).toHaveBeenCalledOnce());
    expect(api.apply.mock.calls[0][0].checksum).toBe("c");
  });

  it("shows the pasted deletion flag, honors an explicit opt-out and resets it for the next document", async () => {
    renderImport();
    const checkbox = screen.getByRole("checkbox", { name: "Delete collections missing from the document" });
    type("\ufeff" + JSON.stringify({ ...pending.document, deleteMissing: true }));
    expect(checkbox).toBeChecked();
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    expect(api.preview.mock.calls[0][0].deleteMissing).toBe(true);
    fireEvent.click(checkbox);
    expect(apply()).toBeDisabled();
    fireEvent.keyDown(editor(), { key: "Enter", ctrlKey: true });
    await waitFor(() => expect(apply()).toBeEnabled());
    expect(api.preview.mock.calls[1][0].deleteMissing).toBe(false);
    expect(checkbox).not.toBeChecked();
    fireEvent.click(checkbox);
    type(json);
    expect(checkbox).not.toBeChecked();
    expect(apply()).toBeDisabled();
    fireEvent.click(preview());
    await waitFor(() => expect(api.preview).toHaveBeenCalledTimes(3));
    expect(api.preview.mock.calls[2][0].deleteMissing).toBeUndefined();
  });

  it("waits for a failed catalog to reload before confirming a deletion, then applies the exact server document", async () => {
    const document = { format: "pgbase.schema/v1", collections: null, deleteMissing: true };
    const change = { definition: { name: "posts", fields: [], indexes: [] }, sql: ["DROP TABLE app.posts"] };
    api.catalog.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce({ version: 9, collections: { posts: { name: "posts", fields: [] } } });
    api.preview.mockResolvedValueOnce({ document, changes: [change], checksum: "approved", policyChecksum: "p", baseVersion: 9 });
    renderImport();
    type('{"format":"pgbase.schema/v1","deleteMissing":true}');
    fireEvent.click(preview());
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(screen.queryByText("Rules or settings only.")).toBeNull();
    expect(apply()).toBeDisabled();
    fireEvent.click(retry);
    await waitFor(() => expect(apply()).toBeEnabled());
    fireEvent.click(apply());
    const dialog = await screen.findByRole("dialog");
    expect(api.apply).not.toHaveBeenCalled();
    fireEvent.change(within(dialog).getByRole("textbox", { name: "Type posts to confirm" }), { target: { value: "posts" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(api.apply).toHaveBeenCalledOnce());
    expect(api.apply.mock.calls[0][0]).toEqual({ document, checksum: "approved", baseVersion: 9 });
  });

  it("refreshes a cached catalog when a restore lowered the schema version", async () => {
    api.catalog.mockResolvedValueOnce({ version: 3, collections: {} }).mockResolvedValueOnce({ version: 1, collections: {} });
    renderImport();
    await waitFor(() => expect(client.getQueryData(["collections"])).toMatchObject({ version: 3 }));
    type(json);
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    expect(api.catalog).toHaveBeenCalledTimes(2);
  });

  it("refetches a catalog older than the plan and requires another preview if the catalog advances past it", async () => {
    const change = { definition: { name: "posts", fields: [], indexes: [] }, sql: ["DROP TABLE app.posts"] };
    const document = { ...pending.document, deleteMissing: true };
    const plan = { document, changes: [change], checksum: "c", policyChecksum: "p", baseVersion: 2 };
    api.preview.mockResolvedValueOnce(plan).mockResolvedValueOnce({ ...plan, baseVersion: 3 });
    api.catalog.mockResolvedValueOnce({ version: 1, collections: {} })
      .mockResolvedValueOnce({ version: 3, collections: { posts: { name: "posts", fields: [] } } });
    renderImport();
    type(JSON.stringify(document));
    fireEvent.click(preview());
    await waitFor(() => expect(api.catalog).toHaveBeenCalledTimes(2));
    await screen.findByText("The schema changed meanwhile. Review again.");
    expect(apply()).toBeDisabled();
    fireEvent.click(preview());
    await waitFor(() => expect(apply()).toBeEnabled());
    fireEvent.click(apply());
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(api.apply).not.toHaveBeenCalled();
  });
});

it("confirms an import that loses data by typing the affected collection name, not a fixed word", async () => {
  const definition = { name: "posts", fields: [], indexes: [] };
  api.preview.mockResolvedValue({ document: pending.document, changes: [{ definition, sql: ["DROP TABLE app.posts"], checksum: "c", baseVersion: 1 }], checksum: "c", policyChecksum: "p", baseVersion: 1 });
  api.apply.mockResolvedValue({ operationId: pending.identity.operationId, status: "committed", version: 2 });
  renderImport();
  fireEvent.change(screen.getByRole("textbox", { name: "Document to import" }), { target: { value: '{"format":"pgbase.schema/v1","collections":[]}' } });
  fireEvent.click(screen.getByRole("button", { name: "Preview" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled());
  fireEvent.click(screen.getByRole("button", { name: "Apply" }));
  const dialog = await screen.findByRole("dialog");
  const phrase = within(dialog).getByRole("textbox", { name: "Type posts to confirm" });
  const confirm = within(dialog).getByRole("button", { name: "Apply" });
  fireEvent.change(phrase, { target: { value: "delete" } });
  expect(confirm).toBeDisabled();
  fireEvent.change(phrase, { target: { value: "posts" } });
  fireEvent.click(confirm);
  await waitFor(() => expect(api.apply).toHaveBeenCalled());
});
it("confirms an import that loses data in several collections by typing the first one's name and lists them all", async () => {
  const change = (name: string) => ({ definition: { name, fields: [], indexes: [] }, sql: [`DROP TABLE app.${name}`], checksum: "c", baseVersion: 1 });
  api.preview.mockResolvedValue({ document: pending.document, changes: [change("posts"), change("tags")], checksum: "c", policyChecksum: "p", baseVersion: 1 });
  api.apply.mockResolvedValue({ operationId: pending.identity.operationId, status: "committed", version: 2 });
  renderImport();
  fireEvent.change(screen.getByRole("textbox", { name: "Document to import" }), { target: { value: '{"format":"pgbase.schema/v1","collections":[]}' } });
  fireEvent.click(screen.getByRole("button", { name: "Preview" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled());
  fireEvent.click(screen.getByRole("button", { name: "Apply" }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).getByText("posts")).toBeInTheDocument();
  expect(within(dialog).getByText("tags")).toBeInTheDocument();
  const phrase = within(dialog).getByRole("textbox", { name: "Type posts to confirm" });
  const confirm = within(dialog).getByRole("button", { name: "Apply" });
  fireEvent.change(phrase, { target: { value: "posts, tags" } });
  expect(confirm).toBeDisabled();
  fireEvent.change(phrase, { target: { value: "posts" } });
  fireEvent.click(confirm);
  await waitFor(() => expect(api.apply).toHaveBeenCalled());
});
