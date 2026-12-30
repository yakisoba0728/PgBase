import { stringify } from "lossless-json";
import type { Collection } from "../api/collections";
import { ApiError } from "../api/http";
import { settleLimited } from "../app/limit";
import type { RecordData, RecordPage } from "../api/records";
import { batchRefused } from "./recordImport";
import { hasExpandField, idsFilter } from "./relation";

export function recordExportName(collection: string, kind: "all" | "selected" | "loaded", partial: boolean): string {
  const stem = `${collection}${kind === "all" ? "" : `-${kind}`}${partial ? "-partial" : ""}`;
  // Valid collection names can be Windows device names even with a .json extension.
  return `${/^(?:con|prn|aux|nul|(?:com|lpt)[1-9])$/i.test(stem) ? "_" : ""}${stem}.json`;
}

/** Four full records per request, or fewer when long Unicode ids exceed the query parser's 4096-byte filter limit. */
export function* exportGroups(selection: string[]) {
  const encoder = new TextEncoder();
  for (let at = 0; at < selection.length;) {
    const ids = selection.slice(at, at + 4);
    let filter = idsFilter(ids);
    while (ids.length > 1 && encoder.encode(filter).length > 4096) {
      ids.pop();
      filter = idsFilter(ids);
    }
    at += ids.length;
    yield { ids, filter };
  }
}

/** Holds only encoded chunks, so an export never retains previously loaded record objects. */
export class RecordExport {
  private readonly chunks: BlobPart[] = ["[\n"];
  private readonly encoder = new TextEncoder();
  private bytes = 4; // The opening and closing delimiters.
  count = 0;

  constructor(private readonly limit = 64 * 1024 * 1024, private readonly keepExpand = false) {}

  static forCollection(collection: Pick<Collection, "fields">): RecordExport {
    return new RecordExport(undefined, hasExpandField(collection));
  }

  append(rows: RecordData[]): boolean {
    for (const row of rows) {
      const { expand: _expand, ...record } = row;
      const text = stringify(this.keepExpand ? row : record) ?? "{}";
      const chunk = this.encoder.encode(this.count ? `,\n${text}` : text);
      if (this.bytes + chunk.length > this.limit) return false;
      this.chunks.push(chunk);
      this.bytes += chunk.length;
      this.count++;
    }
    return true;
  }

  blob(): Blob {
    return new Blob([...this.chunks, "\n]"], { type: "application/json" });
  }
}

/** Rows can move across cursor boundaries while the list is being read. Keep the first occurrence in display order. */
export function uniqueRecords(rows: RecordData[], seen = new Set<string>()): RecordData[] {
  return rows.filter(({ id }) => {
    if (seen.has(id)) return false;
    seen.add(id);
    return true;
  });
}

/** Streams unique rows without keeping previous pages. A false return means the walk was incomplete. */
export async function walkRecordPages(
  fetchPage: (cursor: string | undefined) => Promise<RecordPage>,
  maxPages: number,
  signal: AbortSignal | undefined,
  visit: (rows: RecordData[], page: RecordPage) => boolean | void,
): Promise<boolean> {
  const ids = new Set<string>();
  const cursors = new Set<string>();
  let cursor: string | undefined;
  let minimum = 0;
  for (let page = 0; page < maxPages; page++) {
    signal?.throwIfAborted();
    const result = await fetchPage(cursor);
    signal?.throwIfAborted();
    if (page === 0 && result.totalItems !== undefined) minimum = result.totalItems + (result.totalCapped ? 1 : 0);
    if (visit(uniqueRecords(result.items, ids), result) === false) return false;
    cursor = result.nextCursor;
    if (!cursor) return ids.size >= minimum;
    if (cursors.has(cursor)) return false;
    cursors.add(cursor);
  }
  return false;
}

/** Accumulates the rows for callers that need all IDs together before they can proceed. */
export async function collectAll(
  fetchPage: (cursor: string | undefined) => Promise<RecordPage>,
  maxPages = 100,
  options: { signal?: AbortSignal; onPage?: (items: RecordData[], page: RecordPage) => void } = {},
): Promise<{ items: RecordData[]; complete: boolean }> {
  const items: RecordData[] = [];
  const complete = await walkRecordPages(fetchPage, maxPages, options.signal, (rows, result) => {
    items.push(...rows);
    options.onPage?.(items, result);
  });
  return { items, complete };
}

export interface DeleteOutcome {
  deleted: string[];
  failed: string[];
  /** No reliable response. These ids must be checked before offering a retry. */
  unconfirmed: string[];
  /** The first failure's error. */
  reason?: unknown;
  /** Stopped before every id was tried; the untried ones were left alone. */
  stopped: boolean;
}

/** A filtered retry must keep its filter. Never move uncertain or filtered
 * failures into the ordinary id-only selection. Preserve selections made during the run. */
export function selectionAfterDelete(previous: ReadonlySet<string>, ids: string[], filtered: boolean, outcome: DeleteOutcome) {
  const next = new Set(previous);
  if (filtered) ids.forEach((id) => next.delete(id));
  else outcome.failed.forEach((id) => next.add(id));
  outcome.deleted.forEach((id) => next.delete(id));
  outcome.unconfirmed.forEach((id) => next.delete(id));
  return next;
}

const singleChunk = 24;
// Marks a single delete that was never sent because the run was stopped.
const skipped = Symbol("skipped");

// A session-wide rejection or a rate limit cannot be isolated to a particular id.
const stopOnRejection = (error: unknown) => error instanceof ApiError &&
  (error.status === 401 || error.status === 429 || error.code === "session_changed" || error.code === "csrf_rejected");

// The record endpoint uses the same 404 for a missing row and for a missing (possibly renamed) collection.
const deleteUnconfirmed = (error: unknown) => !batchRefused(error) || (error instanceof ApiError && error.status === 404);

/**
 * Deletes `ids` chunk by chunk: one batch request per chunk while `batchSize` > 1, else single deletes six at a time.
 * A batch is all or nothing, so a refused one is retried record by record to find the ones at fault; a refused
 * batch shape (disabled, or over the limit) switches to single deletes for the rest.
 * A lost response can follow a commit: stop issuing requests and keep those ids out of automatic retries.
 * Once `signal` aborts no further request is sent; requests already sent finish and are counted.
 */
export async function deleteAll(
  ids: string[],
  options: { batchSize: number; batch: (ids: string[]) => Promise<void>; one: (id: string) => Promise<void>; signal: AbortSignal; onProgress: (deleted: number, failed: number) => void },
): Promise<DeleteOutcome> {
  const outcome: DeleteOutcome = { deleted: [], failed: [], unconfirmed: [], stopped: false };
  let size = options.batchSize > 1 ? options.batchSize : 0;
  let at = 0;
  let stop = false;
  while (at < ids.length && !options.signal.aborted && !stop) {
    const chunk = ids.slice(at, at + (size || singleChunk));
    let singles = chunk;
    if (size) {
      try {
        await options.batch(chunk);
        outcome.deleted.push(...chunk);
        singles = [];
      } catch (error) {
        const uncertain = deleteUnconfirmed(error);
        if (uncertain || stopOnRejection(error)) {
          if (uncertain) outcome.unconfirmed.push(...chunk);
          else outcome.failed.push(...chunk);
          outcome.reason ??= error;
          break;
        }
        if (error instanceof ApiError && (error.code === "batch_disabled" || error.status === 400 || error.status === 413)) size = 0;
      }
    }
    const results = await settleLimited(singles, 6, async (id) => {
      if (options.signal.aborted || stop) throw skipped;
      try { await options.one(id); }
      catch (error) {
        if (deleteUnconfirmed(error) || stopOnRejection(error)) stop = true;
        throw error;
      }
    });
    results.forEach((result, index) => {
      if (result.status === "rejected" && result.reason === skipped) return;
      if (result.status === "fulfilled") outcome.deleted.push(singles[index]);
      else {
        if (deleteUnconfirmed(result.reason)) outcome.unconfirmed.push(singles[index]);
        else outcome.failed.push(singles[index]);
        outcome.reason ??= result.reason;
      }
    });
    at += chunk.length;
    options.onProgress(outcome.deleted.length, outcome.failed.length);
  }
  outcome.stopped = outcome.deleted.length + outcome.failed.length + outcome.unconfirmed.length < ids.length;
  return outcome;
}
