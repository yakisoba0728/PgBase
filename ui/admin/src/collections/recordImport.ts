import { LosslessNumber } from "lossless-json";
import type { Collection, CollectionField } from "../api/collections";
import { parseJsonLossless, stringifyJson } from "../api/http";
import { importRequest, type BatchRequest } from "../api/records";

// Reads a records export (the JSON array RecordExport writes) back into a collection through the batch endpoint.
// The file is parsed losslessly: integers past 2^53 and long decimals stay LosslessNumber and are written back with
// their exact digits, and ids, bigint and numeric values are strings throughout. Nothing here rounds a value through a
// JavaScript number.

/** The export's own cap: a file it wrote always fits. */
export const importFileLimit = 64 * 1024 * 1024;
/** How many problems are kept for the preview; the rest are only counted. */
const problemLimit = 100;
/** `{"requests":[` and `]}` around the comma-separated nested requests. */
const envelopeBytes = '{"requests":[]}'.length;
/** The server's limit on a nested request's record id. */
const maximumIdBytes = 1024;

export type ImportMode = "create" | "upsert";

export type ImportProblemCode =
  | "invalid_json"
  | "not_array"
  | "empty"
  | "not_object"
  | "invalid_id"
  | "duplicate_id"
  | "unknown_field"
  | "type_mismatch"
  | "missing_id"
  | "row_too_large";

/** `row` is the 0-based position in the file. */
export interface ImportProblem {
  code: ImportProblemCode;
  row?: number;
  field?: string;
}

/** Keys found in the file that are left out of every request, by reason. */
export interface ImportSkipped {
  /** created_at, updated_at, expand: the server assigns or computes them. */
  system: string[];
  /** autodate fields: read-only. */
  generated: string[];
  /** File fields: attachments are not imported in this version. */
  files: string[];
  /** Password fields: an export holds only an empty placeholder. */
  passwords: string[];
}

export interface ImportFile {
  /** Rows as read, for re-exporting the ones that were skipped. */
  source: Record<string, unknown>[];
  /** Rows without the skipped keys, in file order (the id stays). */
  rows: Record<string, unknown>[];
  problems: ImportProblem[];
  problemCount: number;
  skipped: ImportSkipped;
  /** Rows carrying an id. */
  withId: number;
}

export interface BatchLimits {
  maxRequests: number;
  maxBodyBytes: number;
}

/**
 * The server's cap on a JSON batch body: the 48 MiB record document plus 4 KiB of framing (maximumBatchRequestBytes
 * in internal/api). `batch.maxBodyBytes` (148 MiB + 4 KiB by default) caps multipart batches only; a JSON batch gets
 * the smaller of the two. internal/api/batch_body_limit_test.go pins this line to the Go constant.
 */
export const jsonBatchBodyLimit = 48 * 1024 * 1024 + 4096;

/** The limits an import chunk must fit: the runtime batch settings, with the body capped at the JSON batch limit. */
export function importLimits(batch: BatchLimits): BatchLimits {
  return { maxRequests: batch.maxRequests, maxBodyBytes: Math.min(batch.maxBodyBytes, jsonBatchBodyLimit) };
}

const systemKeys = new Set(["created_at", "updated_at", "expand"]);
const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const integerText = /^-?[0-9]+$/;
const decimalText = /^-?[0-9]+(?:\.[0-9]+)?$/;
const encoder = new TextEncoder();

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value) && !(value instanceof LosslessNumber);
const isNumber = (value: unknown) => typeof value === "number" || value instanceof LosslessNumber;
const isStrings = (value: unknown) => Array.isArray(value) && value.every((item) => typeof item === "string");

/** Whether `value` has the JSON shape the server accepts for `field` (constraints are left to the server). */
export function valueFits(field: CollectionField, value: unknown): boolean {
  if (value === null) return !(field.type === "relation" && field.relation?.cardinality === "multiple");
  switch (field.type) {
    case "boolean":
      return typeof value === "boolean";
    case "integer":
      // int4 on the wire is a plain JSON number; anything past 2^53 is already out of range.
      return typeof value === "number" && Number.isInteger(value) && value >= -2147483648 && value <= 2147483647;
    case "bigint":
      return typeof value === "string" && integerText.test(value);
    case "numeric":
      return typeof value === "string" && decimalText.test(value);
    case "text":
    case "editor":
    case "password":
    case "timestamptz":
    case "autodate":
      return typeof value === "string";
    case "uuid":
      return typeof value === "string" && uuidPattern.test(value);
    case "geoPoint":
      return isObject(value) && isNumber(value.lon) && isNumber(value.lat);
    case "jsonb":
      return field.options?.allowedValues?.length ? isStrings(value) : true;
    case "relation":
      return field.relation?.cardinality === "multiple" ? isStrings(value) : typeof value === "string";
    case "file":
      return true;
  }
}

function idFits(collection: Collection, id: unknown): boolean {
  if (typeof id !== "string" || id === "" || encoder.encode(id).length > maximumIdBytes) return false;
  const policy = collection.recordId;
  if (!policy || policy.kind === "uuid") return uuidPattern.test(id);
  const length = [...id].length;
  return (policy.minLength === undefined || length >= policy.minLength) && (policy.maxLength === undefined || length <= policy.maxLength);
}

/** Parses and checks a records export against `collection` without sending anything. */
export function readImportFile(text: string, collection: Collection): ImportFile {
  const file: ImportFile = { source: [], rows: [], problems: [], problemCount: 0, skipped: { system: [], generated: [], files: [], passwords: [] }, withId: 0 };
  const problem = (code: ImportProblemCode, row?: number, field?: string) => {
    file.problemCount++;
    if (file.problems.length < problemLimit) file.problems.push({ code, ...(row === undefined ? {} : { row }), ...(field === undefined ? {} : { field }) });
  };
  let parsed: unknown;
  try {
    parsed = parseJsonLossless(text.charCodeAt(0) === 0xfeff ? text.slice(1) : text);
  } catch {
    problem("invalid_json");
    return file;
  }
  if (!Array.isArray(parsed)) {
    problem("not_array");
    return file;
  }
  if (parsed.length === 0) {
    problem("empty");
    return file;
  }
  const fields = new Map(collection.fields.map((field) => [field.name, field]));
  const skipped = { system: new Set<string>(), generated: new Set<string>(), files: new Set<string>(), passwords: new Set<string>() };
  const seen = new Set<string>();
  parsed.forEach((row: unknown, index) => {
    if (!isObject(row)) {
      problem("not_object", index);
      return;
    }
    const kept: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(row)) {
      if (key === "id") {
        if (!idFits(collection, value)) problem("invalid_id", index, "id");
        else if (seen.has(value as string)) problem("duplicate_id", index, "id");
        else seen.add(value as string);
        kept.id = value;
        continue;
      }
      if (systemKeys.has(key)) {
        skipped.system.add(key);
        continue;
      }
      const field = fields.get(key);
      if (!field) {
        problem("unknown_field", index, key);
        continue;
      }
      if (field.type === "file" || field.type === "autodate" || field.type === "password") {
        skipped[field.type === "file" ? "files" : field.type === "autodate" ? "generated" : "passwords"].add(key);
        continue;
      }
      if (!valueFits(field, value)) problem("type_mismatch", index, key);
      kept[key] = value;
    }
    if ("id" in kept) file.withId++;
    file.source.push(row);
    file.rows.push(kept);
  });
  file.skipped = { system: [...skipped.system], generated: [...skipped.generated], files: [...skipped.files], passwords: [...skipped.passwords] };
  return file;
}

export interface ImportPlan {
  requests: BatchRequest[];
  /** UTF-8 bytes of each nested request as sent. */
  sizes: number[];
}

/** One nested request per row; create keys are `${key}-${index}`, stable for a loaded file so a resent chunk replays. */
export function planImport(file: ImportFile, collection: string, mode: ImportMode, key: string): ImportPlan {
  const requests = file.rows.map((row, index) => importRequest(collection, row, mode, `${key}-${index}`));
  return { requests, sizes: requests.map((request) => encoder.encode(stringifyJson(request)).length) };
}

/** Problems that depend on the mode and the server's batch limits. */
export function planProblems(file: ImportFile, plan: ImportPlan, mode: ImportMode, limits: BatchLimits): { problems: ImportProblem[]; count: number } {
  const problems: ImportProblem[] = [];
  let count = 0;
  const add = (problem: ImportProblem) => {
    count++;
    if (problems.length < problemLimit) problems.push(problem);
  };
  file.rows.forEach((row, index) => {
    if (mode === "upsert" && !("id" in row)) add({ code: "missing_id", row: index });
    if (envelopeBytes + plan.sizes[index] > limits.maxBodyBytes) add({ code: "row_too_large", row: index });
  });
  return { problems, count };
}

/** End (exclusive) of the chunk starting at `from`: as many requests as fit both the request count and body limits. */
export function chunkEnd(sizes: number[], from: number, limits: BatchLimits): number {
  let end = from;
  let bytes = envelopeBytes;
  while (end < sizes.length && end - from < Math.max(1, limits.maxRequests)) {
    const next = bytes + sizes[end] + (end > from ? 1 : 0);
    if (end > from && next > limits.maxBodyBytes) break;
    bytes = next;
    end++;
  }
  return end;
}

export function countChunks(sizes: number[], from: number, limits: BatchLimits): number {
  let chunks = 0;
  for (let at = from; at < sizes.length; at = chunkEnd(sizes, at, limits)) chunks++;
  return chunks;
}

/** A refused chunk: rows [from, to) were rolled back together. */
export interface ImportFailure {
  from: number;
  to: number;
  error: unknown;
}

export interface ImportOutcome {
  /** The first row not yet saved: where a resumed import starts. */
  next: number;
  failure?: ImportFailure;
  /** Stopped on request before the end. */
  stopped: boolean;
}

/**
 * Sends `requests` from row `from` in chunks sized by `limits`, one atomic batch each, and stops at the first refused
 * chunk so everything before `next` is saved and nothing after it is. Once `signal` aborts no further chunk is sent;
 * a chunk already sent is awaited, so `next` stays exact.
 */
export async function runImport(
  plan: ImportPlan,
  from: number,
  options: { limits: BatchLimits; send: (requests: BatchRequest[]) => Promise<void>; signal: AbortSignal; onProgress: (next: number) => void },
): Promise<ImportOutcome> {
  let at = from;
  while (at < plan.requests.length) {
    if (options.signal.aborted) return { next: at, stopped: true };
    const end = chunkEnd(plan.sizes, at, options.limits);
    try {
      await options.send(plan.requests.slice(at, end));
    } catch (error) {
      return { next: at, failure: { from: at, to: end, error }, stopped: false };
    }
    at = end;
    options.onProgress(at);
  }
  return { next: at, stopped: false };
}
