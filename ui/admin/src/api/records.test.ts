import { afterEach, expect, it, vi } from "vitest";
import * as http from "./http";
import { deleteRecord, deleteRecordsBatch, importRequest, replaceRecordFiles, sendRecordBatch, uploadRecordFile } from "./records";
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  http.onCsrfRejected(async () => null, () => null);
});

it.each(["single", "batch", "filtered batch"])("does not replay a %s delete stopped during same-session recovery", async (kind) => {
  const stop = new AbortController();
  const renew = vi.fn(async () => { stop.abort(); return "a"; });
  http.onCsrfRejected(renew, () => "a");
  const fetchMock = vi.fn().mockResolvedValueOnce(new Response('{"error":{"code":"csrf_rejected"}}', { status: 403 }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  vi.stubGlobal("fetch", fetchMock);
  const pending = kind === "single"
    ? deleteRecord("notes", "r1", { retrySignal: stop.signal })
    : deleteRecordsBatch("notes", ["r1", "r2"], kind === "filtered batch" ? "published = true" : undefined, stop.signal);
  await expect(pending).rejects.toMatchObject({ status: 403, code: "csrf_rejected" });
  expect(renew).toHaveBeenCalledTimes(1);
  expect(fetchMock).toHaveBeenCalledTimes(1);
  expect(fetchMock.mock.calls[0][1].signal).toBeUndefined();
});

it("accepts both deletion envelopes and treats unexpected writes as unconfirmed", async () => {
  const send = vi.spyOn(http, "request");
  send.mockResolvedValueOnce({ results: [{ eventId: "a", status: 204 }] });
  await deleteRecordsBatch("notes", ["r1"]);
  send.mockResolvedValueOnce({ results: [{ eventId: "b" }] });
  await deleteRecordsBatch("notes", ["r1"], "active = true");
  send.mockResolvedValueOnce({ results: [{ eventId: "c", record: { id: "r1" } }] });
  await expect(deleteRecordsBatch("notes", ["r1"], "active = true")).rejects.toMatchObject({ code: "invalid_response" });
  send.mockResolvedValueOnce({ results: [{ eventId: "d", status: 201 }, { eventId: "e", status: 200 }] });
  await expect(deleteRecordsBatch("notes", ["r1", "r2"])).rejects.toMatchObject({ code: "invalid_response" });
});

it("matches each import result to its method and original id in request order", async () => {
  const requests = [
    importRequest("notes", { id: "a+b" }, "upsert"),
    importRequest("notes", { id: "r2" }, "create", "key"),
  ];
  const put = { eventId: "a", status: 200, body: { id: "a+b" } };
  const post = { eventId: "b", status: 201, body: { id: "r2" } };
  const send = vi.spyOn(http, "request").mockResolvedValueOnce({ results: [put, post] });
  await sendRecordBatch(requests);
  for (const results of [[], [put], [post, put], [put, { ...post, body: { id: "other" } }], [put, null]]) {
    send.mockResolvedValueOnce({ results });
    await expect(sendRecordBatch(requests)).rejects.toMatchObject({ code: "invalid_response" });
  }
});

it("replaces a required attachment with one conditional atomic multipart PATCH", async () => {
  const upload = vi.spyOn(http, "upload").mockResolvedValue({ results: [{ body: { id: "CaseSensitive" }, etag: '"next"' }] });
  const file = new File(["new"], "new.txt");
  await replaceRecordFiles("notes", "CaseSensitive", '"before"', "cover", file, "shown-file-id");
  const [path, body] = upload.mock.calls[0];
  const form = body as FormData;
  expect(path).toBe("/api/v1/collections/batch");
  expect(JSON.parse(String(form.get("requests")))).toEqual({ requests: [{ method: "PATCH", url: "/api/v1/collections/notes/records/CaseSensitive", headers: { "If-Match": '"before"' }, body: { cover: { $file: "file_0", $replaces: "shown-file-id" } } }] });
  expect(form.get("file_0")).toBeInstanceOf(File);
});

it.each(["local session", "administrator identity"])("does not upload after the %s changes during file hashing", async (change) => {
  let administrator = "account-A";
  http.onCsrfRejected(async () => administrator, () => administrator);
  const upload = vi.spyOn(http, "upload").mockResolvedValue({ id: "unexpected" });
  let finishHash!: (bytes: ArrayBuffer) => void;
  let beganHash!: () => void;
  const entered = new Promise<void>((resolve) => { beganHash = resolve; });
  const hashing = new Promise<ArrayBuffer>((resolve) => { finishHash = resolve; });
  vi.stubGlobal("crypto", { subtle: { digest: () => { beganHash(); return hashing; } } });
  const file = new File(["attachment"], "file.txt");
  Object.defineProperty(file, "arrayBuffer", { value: async () => new ArrayBuffer(10) });
  const pending = uploadRecordFile("notes", "record-A", "attachment", file);
  await entered;
  if (change === "local session") http.advanceSession();
  else administrator = "account-B";
  finishHash(new ArrayBuffer(32));
  await expect(pending).rejects.toMatchObject({ code: "session_changed" });
  expect(upload).not.toHaveBeenCalled();
});

it("retains the upload file digest and metadata when its administrator stays current", async () => {
  const upload = vi.spyOn(http, "upload").mockResolvedValue({ id: "file" });
  vi.stubGlobal("crypto", { subtle: { digest: async () => new Uint8Array(32).fill(42).buffer } });
  const file = new File(["attachment"], "file.txt");
  Object.defineProperty(file, "arrayBuffer", { value: async () => new ArrayBuffer(10) });
  await expect(uploadRecordFile("notes", "record-A", "attachment", file)).resolves.toEqual({ id: "file" });
  const [path, body, options] = upload.mock.calls[0];
  expect(path).toBe("/api/admin/collections/notes/records/record-A/files/attachment");
  expect((body as FormData).get("file")).toBeInstanceOf(File);
  expect(options?.headers).toEqual({ "X-PgBase-File-Size": String(file.size), "X-PgBase-File-SHA256": "2a".repeat(32) });
});
