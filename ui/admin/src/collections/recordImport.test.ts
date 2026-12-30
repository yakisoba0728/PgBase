import { describe, expect, it, vi } from "vitest";
import type { Collection, CollectionField, FieldType } from "../api/collections";
import { ApiError, parseJson, stringifyJson } from "../api/http";
import type { RecordData } from "../api/records";
import { RecordExport } from "./bulk";
import { batchRefused, chunkEnd, countChunks, decodeImportFile, importLimits, jsonBatchBodyLimit, planImport, planProblems, readImportFile, runImport, valueFits } from "./recordImport";

const field = (name: string, type: FieldType, extra: Partial<CollectionField> = {}): CollectionField => ({
  id: name, name, columnName: name, type, required: false, unique: false, indexed: false, ordinal: 0, hidden: false, presentable: false, ...extra,
});
const relation = (cardinality: "single" | "multiple") => ({
  targetCollectionId: "t", cardinality, minSelect: 0, maxSelect: 0, onDelete: "restrict" as const, valueCodecVersion: 1, storage: { kind: "inline_fk_v1" as const, name: "x" },
});
const products: Collection = {
  id: "c1", name: "products", tableName: "products", createdAt: "",
  fields: [
    field("title", "text"), field("count", "integer"), field("big", "bigint"), field("price", "numeric"), field("payload", "jsonb"),
    field("tags", "jsonb", { options: { allowedValues: ["a", "b"] } }), field("place", "geoPoint"), field("seen", "timestamptz"),
    field("owner", "relation", { relation: relation("single") }), field("parts", "relation", { relation: relation("multiple") }),
    field("photo", "file"), field("touched", "autodate"), field("secret", "password"), field("active", "boolean"), field("ref", "uuid"),
  ],
};
const textIds: Collection = { id: "c2", name: "people", tableName: "people", createdAt: "", recordId: { kind: "text", minLength: 3, maxLength: 15 }, fields: [field("name", "text")] };
const id1 = "019551d0-e9c0-7000-8000-000000000001";
const id2 = "019551d0-e9c0-7000-8000-000000000002";

/** What Export writes for rows the server sent: the grid parses them with the same lossless parser. */
async function exported(json: string): Promise<string> {
  const file = new RecordExport();
  file.append(parseJson(json) as RecordData[]);
  return file.blob().text();
}

describe("reading a records export", () => {
  it("reads UTF-8 and Windows UTF-16 files without replacing malformed bytes", () => {
    expect(decodeImportFile(new TextEncoder().encode("\ufeff가"))).toBe("가");
    expect(decodeImportFile(new Uint8Array([0xff, 0xfe, 0x00, 0xac]))).toBe("가");
    expect(decodeImportFile(new Uint8Array([0xfe, 0xff, 0xac, 0x00]))).toBe("가");
    expect(() => decodeImportFile(new Uint8Array([0x22, 0xff, 0x22]))).toThrow();
    expect(() => decodeImportFile(new Uint8Array([0xff, 0xfe, 0x22]))).toThrow();
  });

  it("accepts the exact export format and keeps ids and exact numbers as written", async () => {
    const text = await exported(`[
      {"id":"${id1}","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z","title":"one","count":7,"big":"9223372036854775807",
       "price":"12345678901234567890.123456789","payload":{"n":123456789012345678901234567890,"f":0.1000000000000000055511151231257827},
       "tags":["a"],"place":{"lon":126.9779692,"lat":37.566535},"seen":"2026-03-04T05:06:07.123456Z","owner":"ada000000000001",
       "parts":["${id2}"],"touched":"2026-01-01T00:00:00Z","secret":"","active":true,"ref":"${id2}","expand":{"owner":{"id":"x"}}},
      {"id":"${id2}","title":null,"count":null,"big":null,"owner":null,"parts":[]}
    ]`);
    const file = readImportFile(text, products);
    expect(file.problemCount).toBe(0);
    expect(file.withId).toBe(2);
    expect(file.skipped).toEqual({ system: ["created_at", "updated_at"], generated: ["touched"], files: [], passwords: ["secret"] });
    expect(Object.keys(file.rows[0])).not.toContain("created_at");
    const plan = planImport(file, "products", "create", "pgbase-import-key");
    const body = stringifyJson(plan.requests[0]);
    for (const exact of ['"big":"9223372036854775807"', '"price":"12345678901234567890.123456789"', '"n":123456789012345678901234567890', '"f":0.1000000000000000055511151231257827', `"id":"${id1}"`, '"owner":"ada000000000001"']) {
      expect(body).toContain(exact);
    }
    expect(plan.requests[0]).toMatchObject({ method: "POST", url: "/api/v1/collections/products/records", headers: { "Idempotency-Key": "pgbase-import-key-0" } });
    expect(plan.sizes[0]).toBe(new TextEncoder().encode(body).length);
  });

  it("upserts by id with PUT and leaves the id out of the body", () => {
    const file = readImportFile(`[{"id":"ada000000000001","name":"Ada"},{"id":"a+b#c","name":"Odd"}]`, textIds);
    expect(file.problemCount).toBe(0);
    const plan = planImport(file, "people", "upsert", "k");
    expect(plan.requests).toEqual([
      { method: "PUT", url: "/api/v1/collections/people/records/ada000000000001", body: { name: "Ada" } },
      { method: "PUT", url: "/api/v1/collections/people/records/a%2Bb%23c", body: { name: "Odd" } },
    ]);
  });

  it.each([
    ["not JSON", "[{", [{ code: "invalid_json" }]],
    ["an object", "{}", [{ code: "not_array" }]],
    ["empty", "[]", [{ code: "empty" }]],
    ["a non-object row", "[1]", [{ code: "not_object", row: 0 }]],
  ])("rejects a file that is %s", (_name, text, problems) => {
    expect(readImportFile(text, products).problems).toEqual(problems);
  });

  it("finds every value that does not fit the schema before anything is sent", () => {
    const text = `[
      {"id":"not-a-uuid","title":1,"count":1.5,"big":12,"price":"1e5","tags":["a",1],"place":[1,2],"owner":["x"],"parts":"x","active":"yes","ref":"nope","extra":1},
      {"id":"${id1}","count":2147483648},
      {"id":"${id1}","big":123456789012345678901234567890}
    ]`;
    const file = readImportFile(text, products);
    expect(file.problems).toEqual([
      { code: "invalid_id", row: 0, field: "id" },
      ...["title", "count", "big", "price", "tags", "place", "owner", "parts", "active", "ref"].map((name) => ({ code: "type_mismatch", row: 0, field: name })),
      { code: "unknown_field", row: 0, field: "extra" },
      { code: "type_mismatch", row: 1, field: "count" },
      { code: "duplicate_id", row: 2, field: "id" },
      { code: "type_mismatch", row: 2, field: "big" },
    ]);
    expect(file.problemCount).toBe(file.problems.length);
  });

  it("checks text ids against the collection's length policy", () => {
    expect(readImportFile(`[{"id":"ab"},{"id":"abc"},{"id":""}]`, textIds).problems).toEqual([
      { code: "invalid_id", row: 0, field: "id" }, { code: "invalid_id", row: 2, field: "id" },
    ]);
  });

  it("catches reserved names, invalid path characters and missing manual text ids before sending a batch", () => {
    const invalid = ["CON", "nUl", "Prn", "aux", "lPt9", "CoM1", "a/b", "a\\b", "a.b", "a b", "a\ud800b"];
    const file = readImportFile(JSON.stringify([...invalid.map((id) => ({ id })), { name: "manual" }]), textIds);
    expect(file.problems).toEqual([
      ...invalid.map((_, row) => ({ code: "invalid_id", row, field: "id" })),
      { code: "id_required", row: invalid.length, field: "id" },
    ]);
    const generated: Collection = { ...textIds, recordId: { kind: "text", autogeneratePattern: "[a-z]{3}" } };
    expect(readImportFile('[{},{"id":"CON1"},{"id":"com0"},{"id":"abc"},{"id":"ABC"},{"id":"😀ab"}]', generated).problemCount).toBe(0);
  });

  it("normalizes UUID spelling for create and duplicate detection, keeping the source untouched", () => {
    const file = readImportFile(JSON.stringify([{ id: id1.toUpperCase() }, { id: id1 }, { id: "00000000-0000-0000-0000-000000000000" }]), products);
    expect(file.rows[0].id).toBe(id1);
    expect(file.source[0].id).toBe(id1.toUpperCase());
    expect(file.problems).toEqual([{ code: "duplicate_id", row: 1, field: "id" }, { code: "invalid_id", row: 2, field: "id" }]);
  });

  it("reports file fields as skipped and strips a byte order mark", () => {
    const file = readImportFile(`﻿[{"title":"x","photo":["f"]}]`, products);
    expect(file.problemCount).toBe(0);
    expect(file.skipped.files).toEqual(["photo"]);
    expect(file.rows).toEqual([{ title: "x" }]);
  });

  it("counts every problem but keeps only the first hundred", () => {
    const file = readImportFile(JSON.stringify(Array.from({ length: 150 }, () => ({ nope: 1 }))), products);
    expect(file.problemCount).toBe(150);
    expect(file.problems).toHaveLength(100);
  });

  it("round-trips unset selections without restoring defaults or keeping a stale value", async () => {
    const json = await exported(JSON.stringify([{ id: id1, tags: null }, { id: id2, tags: [] }]));
    const file = readImportFile(json, products);
    expect(file.problems).toEqual([]);
    for (const mode of ["create", "upsert"] as const) {
      const plan = planImport(file, products.name, mode, "test");
      expect(plan.requests.map((request) => request.body.tags)).toEqual([null, []]);
    }
  });

  it("only allows null where the server does", () => {
    expect(valueFits(products.fields.find((item) => item.name === "parts")!, null)).toBe(false);
    expect(valueFits(products.fields.find((item) => item.name === "owner")!, null)).toBe(true);
    for (const item of [
      field("body", "editor"), field("location", "geoPoint"), field("title", "text", { required: true }),
      field("tags", "jsonb", { required: true, options: { allowedValues: ["a"] } }),
      field("author", "relation", { relation: { ...relation("single"), minSelect: 1 } }),
    ]) expect(valueFits(item, null)).toBe(false);
    const required = field("data", "jsonb", { required: true });
    expect(valueFits(required, null, "postgres")).toBe(true);
    expect(valueFits(required, null, "pocketbase")).toBe(false);
    expect(valueFits(field("location", "geoPoint"), { lon: 1, lat: 2, z: 3 })).toBe(false);
  });

  it("preserves a legacy field named expand and skips computed expansions elsewhere", () => {
    const text = '[{"expand":"stored"}]';
    const legacy = { ...products, fields: [field("expand", "text")] };
    expect(readImportFile(text, legacy).rows).toEqual([{ expand: "stored" }]);
    expect(readImportFile(text, products).skipped.system).toEqual(["expand"]);
  });
});

describe("planning chunks", () => {
  it("needs an id per row to upsert, and every row must fit one request body", () => {
    const file = readImportFile(`[{"title":"no id"},{"id":"${id1}","title":"${"x".repeat(200)}"}]`, products);
    const plan = planImport(file, "products", "upsert", "k");
    expect(planProblems(file, plan, "upsert", { maxRequests: 50, maxBodyBytes: 200 })).toEqual({
      problems: [{ code: "missing_id", row: 0 }, { code: "row_too_large", row: 1 }], count: 2,
    });
    expect(planProblems(file, plan, "create", { maxRequests: 50, maxBodyBytes: 1 << 20 }).count).toBe(0);
  });

  it("checks body sizes from the resume row while retaining original row numbers", () => {
    const file = readImportFile('[{},{},{}]', products);
    const plan = { ...planImport(file, "products", "create", "k"), sizes: [110, 50, 101] };
    expect(planProblems(file, plan, "create", { maxRequests: 10, maxBodyBytes: 100 }, 1)).toEqual({
      count: 1, problems: [{ code: "row_too_large", row: 2 }],
    });
  });

  it("splits by the request count and by body bytes, including the envelope and commas", () => {
    const sizes = [10, 10, 10, 10, 10];
    expect(chunkEnd(sizes, 0, { maxRequests: 2, maxBodyBytes: 1000 })).toBe(2);
    // {"requests":[]} is 15 bytes: 15 + 10 + 1 + 10 = 36 fits, a third request needs 47.
    expect(chunkEnd(sizes, 0, { maxRequests: 50, maxBodyBytes: 46 })).toBe(2);
    expect(chunkEnd(sizes, 0, { maxRequests: 50, maxBodyBytes: 47 })).toBe(3);
    expect(chunkEnd(sizes, 3, { maxRequests: 50, maxBodyBytes: 1000 })).toBe(5);
    // A single request is always sent alone, even over the limit (planProblems blocks it beforehand).
    expect(chunkEnd([500], 0, { maxRequests: 50, maxBodyBytes: 100 })).toBe(1);
    expect(countChunks(sizes, 1, { maxRequests: 2, maxBodyBytes: 1000 })).toBe(2);
  });

  it("caps chunks at the server's JSON batch limit, not the multipart batch.maxBodyBytes", () => {
    // Default settings: batch.maxBodyBytes is 148 MiB + 4 KiB, but the server refuses a JSON batch over 48 MiB + 4 KiB.
    const defaults = { maxRequests: 50, maxBodyBytes: 148 * 1024 * 1024 + 4096 };
    const limits = importLimits(defaults);
    expect(jsonBatchBodyLimit).toBe(48 * 1024 * 1024 + 4096);
    expect(limits).toEqual({ maxRequests: 50, maxBodyBytes: jsonBatchBodyLimit });
    // 20 rows of 2.5 MiB (about 50 MiB in all) fit one 148 MiB chunk but must be split for the JSON cap.
    const sizes = Array.from({ length: 20 }, () => 2.5 * 1024 * 1024);
    expect(chunkEnd(sizes, 0, defaults)).toBe(20);
    const end = chunkEnd(sizes, 0, limits);
    expect(end).toBe(19);
    const body = '{"requests":[]}'.length + sizes.slice(0, end).reduce((sum, size) => sum + size, 0) + end - 1;
    expect(body).toBeLessThanOrEqual(jsonBatchBodyLimit);
    expect(countChunks(sizes, 0, limits)).toBe(2);
    // A row over the JSON cap is reported before anything is sent, even though it fits batch.maxBodyBytes.
    const file = readImportFile(`[{"id":"${id1}","title":"big"}]`, products);
    // The row's encoded size, set directly: parsing a real 48 MiB row is too slow for a unit test.
    const plan = { ...planImport(file, "products", "upsert", "k"), sizes: [jsonBatchBodyLimit] };
    expect(planProblems(file, plan, "upsert", defaults).count).toBe(0);
    expect(planProblems(file, plan, "upsert", limits)).toEqual({ problems: [{ code: "row_too_large", row: 0 }], count: 1 });
    // A lower configured cap still wins.
    expect(importLimits({ maxRequests: 10, maxBodyBytes: 1 << 20 })).toEqual({ maxRequests: 10, maxBodyBytes: 1 << 20 });
  });
});

describe("running an import", () => {
  it("only reports confirmed API refusals as rolled back", () => {
    expect(batchRefused(new ApiError(422, "validation_failed", "bad"))).toBe(true);
    expect(batchRefused(new ApiError(503, "batch_disabled", "off"))).toBe(true);
    for (const error of [new TypeError(), new ApiError(0, "network_error", ""), new ApiError(502, "gateway_error", ""), new ApiError(200, "invalid_response", ""), new ApiError(408, "timeout", "")]) {
      expect(batchRefused(error)).toBe(false);
    }
  });

  const plan = planImport(readImportFile(JSON.stringify(Array.from({ length: 5 }, (_, index) => ({ title: `r${index}` }))), products), "products", "create", "k");
  const limits = { maxRequests: 2, maxBodyBytes: 1 << 20 };

  it("uses the same unconfirmed boundary for the preview and the requests", async () => {
    const larger = { ...limits, maxRequests: 5 };
    expect(countChunks(plan.sizes, 0, larger, 2)).toBe(2);
    const send = vi.fn().mockResolvedValue(undefined);
    const result = await runImport(plan, 0, { limits: larger, unconfirmedEnd: 2, send, signal: new AbortController().signal, onProgress: () => {} });
    expect(send.mock.calls.map(([chunk]) => chunk)).toEqual([plan.requests.slice(0, 2), plan.requests.slice(2)]);
    expect(result).toEqual({ next: 5, stopped: false });
  });

  it("sends chunk after chunk and reports the next row", async () => {
    const send = vi.fn().mockResolvedValue(undefined);
    const progress: number[] = [];
    const outcome = await runImport(plan, 0, { limits, send, signal: new AbortController().signal, onProgress: (next) => progress.push(next) });
    expect(send.mock.calls.map(([chunk]) => chunk.length)).toEqual([2, 2, 1]);
    expect(progress).toEqual([2, 4, 5]);
    expect(outcome).toEqual({ next: 5, stopped: false });
  });

  it("stops at a refused chunk so it can resume from that chunk's first row", async () => {
    const refused = new ApiError(422, "validation_failed", "bad", { title: ["required"] });
    const send = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(refused);
    const outcome = await runImport(plan, 0, { limits, send, signal: new AbortController().signal, onProgress: () => {} });
    expect(outcome).toEqual({ next: 2, failure: { from: 2, to: 4, error: refused }, stopped: false });
    expect(send).toHaveBeenCalledTimes(2);
    send.mockReset().mockResolvedValue(undefined);
    const resumed = await runImport(plan, 2, { limits, send, signal: new AbortController().signal, onProgress: () => {} });
    expect(send.mock.calls[0][0]).toEqual(plan.requests.slice(2, 4));
    expect(resumed.next).toBe(5);
  });

  it("finishes the chunk in flight and sends no more once stopped", async () => {
    const abort = new AbortController();
    const send = vi.fn().mockImplementation(async () => abort.abort());
    const outcome = await runImport(plan, 1, { limits, send, signal: abort.signal, onProgress: () => {} });
    expect(send).toHaveBeenCalledTimes(1);
    expect(outcome).toEqual({ next: 3, stopped: true });
  });
});
