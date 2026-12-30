import { afterEach, describe, expect, it } from "vitest";
import type { Collection, CollectionField, FieldType } from "../api/collections";
import { visibleRange } from "../components/virtualRows";
import { ApiError, parseJson } from "../api/http";
import type { RecordData } from "../api/records";
import { collectAll, deleteAll, exportGroups, RecordExport, recordExportName, selectionAfterDelete } from "./bulk";
import { moveColumn, orderedColumns, toggleColumn, visibleColumns } from "./columns";
import { changedFields, keepDraft, clearDraft, readDraft, writeDraft } from "./recordDraft";
import { expandFor, htmlText, labelField, recordLabel, relationSearchFilter } from "./relation";

const field = (name: string, type: FieldType, extra: Partial<CollectionField> = {}): CollectionField => ({
  id: name, name, columnName: name, type, required: false, unique: false, indexed: false, ordinal: 0, hidden: false, presentable: false, ...extra,
});
const collection = (fields: CollectionField[], extra: Partial<Collection> = {}): Collection => ({ id: "c1", name: "posts", tableName: "posts", fields, createdAt: "", ...extra });

describe("column preferences", () => {
  const available = ["title", "body", "score", "created_at"];
  it("keeps the saved order, drops removed fields and appends new ones", () => {
    expect(visibleColumns(available, { order: ["score", "gone", "title"], hidden: ["body"] })).toEqual(["score", "title", "created_at"]);
  });
  it("moves and toggles columns", () => {
    const moved = moveColumn(available, { order: [], hidden: [] }, "score", -1);
    expect(orderedColumns(available, moved)).toEqual(["title", "score", "body", "created_at"]);
    expect(moveColumn(available, moved, "title", -1)).toBe(moved);
    expect(toggleColumn(toggleColumn(moved, "body", false), "body", true).hidden).toEqual([]);
  });
});

function readExport(file: RecordExport): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(reader.error);
    reader.readAsText(file.blob());
  });
}

it("keeps exact JSON numbers in a legacy expand field and strips only expansion envelopes", async () => {
  const source = '{"id":"1","expand":{"value":12345678901234567890123456789,"cost":0.100000000000000005551115}}';
  const row = parseJson(source) as RecordData;
  const legacy = RecordExport.forCollection(collection([field("expand", "jsonb")]));
  const ordinary = RecordExport.forCollection(collection([]));
  expect(legacy.append([row])).toBe(true);
  expect(ordinary.append([row])).toBe(true);
  expect(await readExport(legacy)).toBe(`[\n${source}\n]`);
  expect(await readExport(ordinary)).toBe('[\n{"id":"1"}\n]');
});

it("caps JSON exports by encoded bytes while preserving complete records and exact values", async () => {
  const file = new RecordExport(36);
  expect(file.append([{ id: "1", label: "가", expand: { out: { id: "omit" } } }])).toBe(true);
  expect(file.append([{ id: "2", label: "too large" }])).toBe(false);
  expect(file.count).toBe(1);
  expect(file.blob().size).toBeLessThanOrEqual(36);
  expect(JSON.parse(await readExport(file))).toEqual([{ id: "1", label: "가" }]);
});

describe("record drafts", () => {
  const fields = [field("title", "text"), field("secret", "password"), field("api_token", "text"), field("done", "boolean")];
  const scope = { admin: "a", collection: "c", record: "r" };
  afterEach(() => clearDraft(scope));

  it("stores only changed, persistable fields", () => {
    const initial = { title: "a", secret: "", api_token: "x", done: false };
    expect(changedFields(fields, initial, initial)).toBeNull();
    expect(changedFields(fields, { title: "b", secret: "pw", api_token: "y", done: true }, initial)).toEqual({ title: "b", done: true });
  });

  it("isolates create drafts, existing records named new, and the ambiguous legacy key", () => {
    const creating = { ...scope, record: null };
    const existing = { ...scope, record: "new" };
    const legacy = "pgbase.records.draft:a:c:new";
    localStorage.setItem(legacy, JSON.stringify({ savedAt: 1000, fields: { title: "ambiguous" } }));
    try {
      expect(readDraft(creating, fields, 2000)).toBeNull();
      expect(readDraft(existing, fields, 2000)).toBeNull();
      writeDraft(creating, { title: "create" }, 1000);
      writeDraft(existing, { title: "existing" }, 1000);
      expect(readDraft(creating, fields, 2000)?.fields).toEqual({ title: "create" });
      expect(readDraft(existing, fields, 2000)?.fields).toEqual({ title: "existing" });
    } finally {
      clearDraft(creating);
      clearDraft(existing);
      localStorage.removeItem(legacy);
    }
  });

  it("restores fresh drafts, drops expired or mistyped ones", () => {
    writeDraft(scope, { title: "b", done: "yes" }, 1000);
    expect(readDraft(scope, fields, 2000)?.fields).toEqual({ title: "b" });
    expect(readDraft(scope, fields, 1000 + 8 * 24 * 3600 * 1000)).toBeNull();
    expect(readDraft(scope, fields, 2000)).toBeNull();
  });
});

describe("relations", () => {
  const authors = collection([field("bio", "editor", { ordinal: 1 }), field("email", "text", { ordinal: 2, unique: true }), field("name", "text", { ordinal: 3, presentable: true })]);
  it("labels records with the presentable field, falling back to the id", () => {
    expect(labelField(authors)?.name).toBe("name");
    expect(labelField(collection([field("email", "text", { unique: true })]))?.name).toBe("email");
    expect(recordLabel({ id: "1", name: "Ada" }, labelField(authors), "1")).toBe("Ada");
    expect(recordLabel(undefined, labelField(authors), "1")).toBe("1");
  });
  it("builds search filters that escape quotes and only match ids that can exist", () => {
    expect(relationSearchFilter(authors, "  ")).toBe("");
    expect(relationSearchFilter(authors, "O'Hara")).toBe("name:lower ~ 'o''hara'");
    expect(relationSearchFilter(authors, "01a1d080-ebcf-7ea9-9a95-7cf7ca573cd2")).toBe("name:lower ~ '01a1d080-ebcf-7ea9-9a95-7cf7ca573cd2' || id = '01a1d080-ebcf-7ea9-9a95-7cf7ca573cd2'");
    expect(relationSearchFilter(collection([]), "abc")).toBeNull();
    expect(relationSearchFilter(collection([], { recordId: { kind: "text" } }), "abc")).toBe("id = 'abc'");
  });
  it("expands at most ten relation fields", () => {
    const many = collection(Array.from({ length: 12 }, (_, index) => field(`r${index}`, "relation")));
    expect(expandFor(many).split(",")).toHaveLength(10);
    expect(expandFor(many, ["r3", "x"])).toBe("r3");
  });
  it("omits automatic expansion only when the schema has a field named expand, even if projected away", () => {
    const fields = [field("owner", "relation"), field("expanded", "text"), field("team", "relation")];
    const ordinary = collection(fields);
    const legacy = collection([...fields, field("expand", "jsonb")]);
    expect(expandFor(ordinary)).toBe("owner,team");
    expect(expandFor(ordinary, ["owner"])).toBe("owner");
    expect(expandFor(legacy)).toBe("");
    expect(expandFor(legacy, ["owner"])).toBe("");
  });
  it("summarises HTML as plain text", () => {
    expect(htmlText("<h2>T&lt;1&gt;</h2><script>x()</script><p>a&nbsp;b</p>")).toBe("T<1> a b");
    expect(htmlText("<p>c<em>e</em>ll</p><p>next</p>")).toBe("cell next");
  });
});

describe("bulk helpers", () => {
  it("keeps failed filtered ids out of direct retries without losing new selections", () => {
    const ids = ["deleted", "failed", "uncertain"];
    const selected = new Set([...ids, "chosen-later"]);
    const outcome = { deleted: ["deleted"], failed: ["failed"], unconfirmed: ["uncertain"], stopped: false };
    expect(selectionAfterDelete(selected, ids, true, outcome)).toEqual(new Set(["chosen-later"]));
    expect(selectionAfterDelete(selected, ids, false, outcome)).toEqual(new Set(["failed", "chosen-later"]));
    expect(selected).toEqual(new Set([...ids, "chosen-later"]));
  });

  it("escapes only complete Windows device names in export filenames", () => {
    for (const name of ["con", "PRN", "aux", "nul", "com1", "lpt9"]) {
      expect(recordExportName(name, "all", false)).toBe(`_${name}.json`);
    }
    expect(recordExportName("com10", "all", false)).toBe("com10.json");
    expect(recordExportName("contact", "all", false)).toBe("contact.json");
    expect(recordExportName("con", "selected", true)).toBe("con-selected-partial.json");
    expect(recordExportName("nul", "loaded", false)).toBe("nul-loaded.json");
    expect(recordExportName("aux", "all", true)).toBe("aux-partial.json");
  });

  it("fits the filter byte limit without skipping or reordering long Unicode record ids", () => {
    const ids = ["a", "b", "c", "d"].map((tail) => "🦚".repeat(254) + tail);
    ids.push("last");
    const groups = [...exportGroups(ids)];
    expect(groups.map((group) => group.ids.length)).toEqual([3, 2]);
    expect(groups.flatMap((group) => group.ids)).toEqual(ids);
    for (const { filter } of groups) expect(new TextEncoder().encode(filter).length).toBeLessThanOrEqual(4096);
  });

  it("walks pages until the cursor ends or the page cap", async () => {
    const pages = [{ items: [{ id: "1" }], nextCursor: "a" }, { items: [{ id: "2" }] }];
    expect(await collectAll(async (cursor) => pages[cursor ? 1 : 0])).toEqual({ items: [{ id: "1" }, { id: "2" }], complete: true });
    expect((await collectAll(async () => pages[0], 3)).complete).toBe(false);
  });

  it("collects each id once and stops on a repeated cursor", async () => {
    const pages = [
      { items: [{ id: "1" }, { id: "2" }], nextCursor: "a" },
      { items: [{ id: "2" }, { id: "3" }], nextCursor: "b" },
      { items: [{ id: "1" }], nextCursor: "a" },
    ];
    const result = await collectAll(async () => pages.shift()!);
    expect(result).toEqual({ items: [{ id: "1" }, { id: "2" }, { id: "3" }], complete: false });
  });

  it("does not report a full export when fewer unique ids arrive than the first page promised", async () => {
    const fetch = async (cursor?: string) => cursor
      ? { items: [{ id: "1" }, { id: "2" }] }
      : { items: [{ id: "1" }], totalItems: 3, nextCursor: "next" };
    expect(await collectAll(fetch)).toEqual({ items: [{ id: "1" }, { id: "2" }], complete: false });
    expect((await collectAll(async () => ({ items: [{ id: "1" }], totalItems: 1, totalCapped: true }))).complete).toBe(false);
  });

  it("ignores the final page when cancellation wins while waiting for a response", async () => {
    const abort = new AbortController();
    const received: string[] = [];
    await expect(collectAll(async () => {
      abort.abort();
      return { items: [{ id: "late" }] };
    }, 1, { signal: abort.signal, onPage: (items) => received.push(...items.map(({ id }) => id)) })).rejects.toMatchObject({ name: "AbortError" });
    expect(received).toEqual([]);
  });
});

describe("deleteAll", () => {
  const ids = Array.from({ length: 60 }, (_, index) => `r${index}`);
  const run = (options: Partial<Parameters<typeof deleteAll>[1]> & { signal?: AbortSignal }) =>
    deleteAll(ids, { batchSize: 0, batch: async () => {}, one: async () => {}, signal: new AbortController().signal, onProgress: () => {}, ...options });

  it("sends one batch per chunk and reports progress", async () => {
    const chunks: number[] = [];
    const progress: number[] = [];
    const outcome = await run({ batchSize: 25, batch: async (chunk) => void chunks.push(chunk.length), onProgress: (done) => progress.push(done) });
    expect(chunks).toEqual([25, 25, 10]);
    expect(progress).toEqual([25, 50, 60]);
    expect(outcome).toMatchObject({ failed: [], stopped: false });
    expect(outcome.deleted).toHaveLength(60);
  });
  it("retries a refused atomic batch record by record", async () => {
    const outcome = await run({
      batchSize: 50,
      batch: async (chunk) => { if (chunk.includes("r3")) throw new ApiError(409, "restricted", "no"); },
      one: async (id) => {
        if (id === "r3") throw new ApiError(409, "restricted", "no");
      },
    });
    expect(outcome.failed).toEqual(["r3"]);
    expect(outcome.reason).toBeInstanceOf(ApiError);
    expect(outcome.deleted).toHaveLength(59);
  });
  it("falls back to single deletes for good when batches are disabled", async () => {
    let batches = 0;
    const singles: string[] = [];
    await run({ batchSize: 10, batch: async () => { batches++; throw new ApiError(503, "batch_disabled", "off"); }, one: async (id) => void singles.push(id) });
    expect(batches).toBe(1);
    expect(singles).toHaveLength(60);
  });
  it.each([
    new ApiError(0, "network_error", "Connection lost"),
    new ApiError(404, "not_found", "Record or collection not found"),
    new ApiError(408, "timeout", "Request timed out"),
    new ApiError(500, "internal", "Internal error"),
    new ApiError(200, "invalid_response", "Response could not be read"),
    new Error("Response stream ended"),
  ])("never replays a batch with an unknown outcome (%s)", async (error) => {
    const singles: string[] = [];
    const batches: string[][] = [];
    const result = await run({
      batchSize: 20,
      batch: async (chunk) => { batches.push(chunk); if (batches.length === 2) throw error; },
      one: async (id) => void singles.push(id),
    });
    expect(batches).toHaveLength(2);
    expect(singles).toEqual([]);
    expect(result).toEqual({ deleted: ids.slice(0, 20), unconfirmed: ids.slice(20, 40), failed: [], stopped: true, reason: error });
  });
  it.each(["invalid_response", "not_found"])("keeps a 404 (%s) separate from confirmed rejections while in-flight deletes finish", async (code) => {
    const sent: string[] = [];
    const result = await run({ one: async (id) => {
      sent.push(id);
      if (id === "r0") throw new ApiError(404, code, "Record or collection not found");
      if (id === "r1") throw new ApiError(409, "restricted", "In use");
    } });
    expect(sent).toEqual(ids.slice(0, 6));
    expect(result).toMatchObject({ deleted: ids.slice(2, 6), failed: ["r1"], unconfirmed: ["r0"], stopped: true });
  });
  it("does not turn a rate-limited batch into many more requests", async () => {
    const error = new ApiError(429, "rate_limited", "Try later");
    const singles: string[] = [];
    const result = await run({
      batchSize: 10, batch: async () => { throw error; }, one: async (id) => void singles.push(id),
    });
    expect(result).toEqual({ deleted: [], unconfirmed: [], failed: ids.slice(0, 10), stopped: true, reason: error });
    expect(singles).toEqual([]);
  });
  it("stops issuing requests once cancelled; what was sent stays deleted", async () => {
    const abort = new AbortController();
    const sent: string[] = [];
    const outcome = await run({ signal: abort.signal, one: async (id) => void sent.push(id), onProgress: () => abort.abort() });
    expect(sent).toHaveLength(24);
    expect(outcome).toMatchObject({ stopped: true, failed: [] });
    expect(outcome.deleted).toEqual(sent);
  });
  it("sends nothing more once cancelled mid-chunk", async () => {
    const abort = new AbortController();
    const sent: string[] = [];
    const outcome = await run({ signal: abort.signal, one: async (id) => { sent.push(id); if (sent.length === 3) abort.abort(); } });
    expect(sent.length).toBeLessThanOrEqual(8);
    expect(outcome.stopped).toBe(true);
    expect(outcome.deleted).toEqual(sent);
  });
});

describe("visibleRange", () => {
  it("renders only the rows in view plus overscan", () => {
    expect(visibleRange(0, 400, 40, 20000, 5)).toEqual({ start: 0, end: 15 });
    expect(visibleRange(40_000, 400, 40, 20000, 5)).toEqual({ start: 995, end: 1015 });
    expect(visibleRange(10_000_000, 400, 40, 100, 5)).toEqual({ start: 99, end: 100 });
    expect(visibleRange(0, 400, 40, 0)).toEqual({ start: 0, end: 0 });
  });
});

it("keeps sensitive 412 edits only in memory and rejects mismatched persisted shapes", () => {
  const scope = { admin: "a", collection: "c", record: "r" };
  const fields = [field("api_token", "text"), field("title", "text"), field("tags", "jsonb", { options: { allowedValues: ["a"] } })];
  writeDraft(scope, { title: ["wrong"], tags: "wrong" });
  expect(readDraft(scope, fields)).toBeNull();
  keepDraft(scope, { api_token: "secret", title: "mine" });
  expect(readDraft(scope, fields)?.fields).toEqual({ api_token: "secret", title: "mine" });
  expect(JSON.stringify(localStorage)).not.toContain("secret");
  clearDraft(scope);
});

it("restores a stored geoPoint draft", () => {
  const scope = { admin: "a", collection: "c", record: "geo" };
  writeDraft(scope, { place: ["126.9", "37.5"] });
  expect(readDraft(scope, [field("place", "geoPoint")])?.fields).toEqual({ place: ["126.9", "37.5"] });
  clearDraft(scope);
});

it("clearing a draft also forgets edits kept in memory", () => {
  const scope = { admin: "a", collection: "c", record: "mem" };
  keepDraft(scope, { title: "kept" });
  clearDraft(scope);
  expect(readDraft(scope, [field("title", "text")])).toBeNull();
});
