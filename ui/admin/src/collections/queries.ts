import { useEffect, useState } from "react";
import { infiniteQueryOptions, queryOptions, useQuery, type InfiniteData, type QueryClient } from "@tanstack/react-query";
import { listCollections, type Collection } from "../api/collections";
import { captureSessionScope } from "../api/http";
import { fileURL, getRecord, listRecordFiles, listRecordHistory, listRecords, mintFileToken, publicFileURL, type RecordData, type RecordPage, type StoredFile } from "../api/records";
import { freshFor, pageWindow } from "../app/queries";
import type { Translate } from "../i18n";
import { storedVisibleColumns } from "./columns";
import { expandFor } from "./relation";
import { buildFilter } from "./useRecordsUrl";

export const collectionsQuery = queryOptions({
  queryKey: ["collections"],
  queryFn: ({ signal }) => listCollections(signal),
  select: (catalog): Collection[] => Object.values(catalog.collections).sort((a, b) => a.name.localeCompare(b.name)),
  staleTime: freshFor.catalog,
});

/** After a schema write (apply, import, delete): both catalogs are fetched again (other screens are marked stale by markStale). */
export function catalogChanged(queryClient: QueryClient) {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: collectionsQuery.queryKey }),
    queryClient.invalidateQueries({ queryKey: ["auth", "collections"] }),
  ]);
}

export function useCollection(name: string) {
  const query = useQuery(collectionsQuery);
  const { data, refetch } = query;
  const collection = data?.find((candidate) => candidate.name === name);
  // The catalog is cached for minutes: a name it lacks (made in another tab) is looked up once more before "missing".
  const [checked, setChecked] = useState<string | null>(null);
  const unchecked = name !== "" && data !== undefined && !collection && checked !== name;
  useEffect(() => {
    if (!unchecked) return;
    setChecked(name);
    void refetch();
  }, [unchecked, name, refetch]);
  return { ...query, collection, looking: query.isPending || unchecked || (!collection && query.isFetching) };
}

// The server's page maximum: fewer round trips when scrolling through large collections.
const pageSize = 200;

export const recordListKey = (collection: string) => ["records", collection, "list"] as const;

export const recordsQuery = (collection: string, filter: string, sort: string, expand: string, { fields = "", fileFields = "" } = {}) =>
  infiniteQueryOptions({
    queryKey: [...recordListKey(collection), { filter, sort, expand, fields, fileFields }] as const,
    queryFn: async ({ pageParam, signal, client }) => {
      const page = await listRecords(collection, {
        filter: filter || undefined, sort: sort || undefined, expand: expand || undefined, fields: fields || undefined,
        cursor: pageParam, limit: pageSize, total: pageParam ? undefined : true,
        files: fileFields ? true : undefined, fileFields: fileFields || undefined, signal,
      });
      for (const [id, fields] of Object.entries(page.fileMetadata ?? {})) {
        for (const [field, files] of Object.entries(fields)) client.setQueryData(recordFilesQuery(collection, id, field).queryKey, files);
      }
      const { fileMetadata: _fileMetadata, ...rows } = page;
      return rows;
    },
    ...pageWindow,
    getNextPageParam: (page) => page.nextCursor,
    // Refetching an infinite list replays every loaded page; past a few pages that is left to Refresh.
    refetchOnMount: (query) => (query.state.data?.pages.length ?? 0) <= 3,
    refetchOnReconnect: (query) => (query.state.data?.pages.length ?? 0) <= 3,
  });

/** The grid and its prefetch share a query for the current filter, sort and visible fields. */
export function recordsListQuery(collection: Collection, filter: string, sort: string, visible = storedVisibleColumns(collection)) {
  const columns = new Set(visible);
  const files = new Set(collection.fields.filter((field) => field.type === "file").map((field) => field.name));
  const fileFields = [...files].filter((field) => columns.has(field)).sort().join(",");
  const expand = expandFor(collection, visible);
  const showsEveryValue = ["created_at", "updated_at", ...collection.fields.filter((field) => field.type !== "password" && field.type !== "file").map((field) => field.name)].every((field) => columns.has(field));
  const projection = [...new Set(["id", ...visible.filter((name) => !files.has(name)), ...(expand ? ["expand"] : [])])].sort();
  const fields = !showsEveryValue && projection.length <= 100 ? projection.join(",") : "";
  // Very wide file layouts use the normal per-field fallback, keeping the request URL bounded.
  return recordsQuery(collection.name, buildFilter(filter, collection.fields), sort, expand, { fields, fileFields: fileFields.length <= 2048 ? fileFields : "" });
}

/** "200 of 1,234 loaded" while pages remain (the first page carries the bounded total), else the loaded count. */
export function countText(t: Translate, loaded: number, more: boolean, first?: Pick<RecordPage, "totalItems" | "totalCapped">): string {
  if (!more || first?.totalItems === undefined) return t("records.count", { count: loaded });
  return t(first.totalCapped ? "records.loadedOfAtLeast" : "records.loadedOf", { count: loaded, total: first.totalItems.toLocaleString() });
}

type ListKey = ["records", string, "list", { filter: string; sort: string; fields?: string; expand?: string }];

/**
 * A saved record replaces its loaded row where neither membership nor place can have changed (no filter, the default
 * created_at order) and its relation labels still hold; other lists that show it start over from the first page.
 */
export function replaceInLists(queryClient: QueryClient, collection: string, record: RecordData) {
  for (const query of queryClient.getQueryCache().findAll({ queryKey: recordListKey(collection) })) {
    const data = query.state.data as InfiniteData<RecordPage> | undefined;
    const row = data?.pages.flatMap((page) => page.items).find((item) => item.id === record.id);
    if (!data || !row) continue;
    const { filter, sort, fields, expand } = (query.queryKey as ListKey)[3];
    // Only a query that requested relation labels has an expansion envelope. A legacy expand field is ordinary data.
    const relinked = expand && Object.keys(row.expand ?? {}).some((name) => JSON.stringify(row[name]) !== JSON.stringify(record[name]));
    if (filter || sort || relinked) {
      void queryClient.resetQueries({ queryKey: query.queryKey, exact: true });
      continue;
    }
    const selected = fields ? new Set(fields.split(",")) : undefined;
    const values = selected ? Object.fromEntries(Object.entries(record).filter(([field]) => selected.has(field))) : record;
    queryClient.setQueryData<InfiniteData<RecordPage>>(query.queryKey, {
      ...data,
      pages: data.pages.map((page) => ({ ...page, items: page.items.map((item) => (item.id === record.id ? { ...values, id: record.id, ...(expand ? { expand: item.expand } : {}) } : item)) })),
    });
  }
}
/** A new record's place depends on the server's order: lists start over from the first page. */
export function addToLists(queryClient: QueryClient, collection: string, _record: RecordData) {
  void queryClient.resetQueries({ queryKey: recordListKey(collection) });
}

/** Drops deleted records from the loaded pages in place (no refetch of every loaded page); an exact total shrinks with them, so "N matching" stays true. */
export function removeFromLists(queryClient: QueryClient, collection: string, ids: string[]) {
  const gone = new Set(ids);
  queryClient.setQueriesData<InfiniteData<RecordPage>>({ queryKey: recordListKey(collection) }, (data) => {
    if (!data) return data;
    let removed = 0;
    const pages = data.pages.map((page) => {
      const items = page.items.filter((item) => !gone.has(item.id));
      removed += page.items.length - items.length;
      return { ...page, items };
    });
    const first = pages[0];
    if (first?.totalItems !== undefined && !first.totalCapped) pages[0] = { ...first, totalItems: Math.max(0, first.totalItems - removed) };
    return { ...data, pages };
  });
}

/** `expand` only shapes the fetch (relation labels), not the key, so a save can replace the cached record. */
export const recordQuery = (collection: string, id: string, expand = "") =>
  queryOptions({
    queryKey: ["records", collection, "one", id],
    queryFn: ({ signal }) => getRecord(collection, id, { signal, expand: expand || undefined }),
    // The open form is keyed by ETag: only an explicit reload or a save may replace it,
    // and nothing is kept once the pane closes, so reopening always fetches fresh.
    staleTime: Infinity,
    gcTime: 0,
    refetchOnReconnect: false,
  });

// shortcut: per-row file requests share one small pool instead of a per-page file endpoint;
// upgrade when the server lists a page's files (or mints tokens) in one request.
let free = 4;
const waiting: (() => void)[] = [];

/** Runs `task` once one of the pool's slots is free; a query cancelled while queued never runs. */
export async function pooled<T>(signal: AbortSignal | undefined, task: () => Promise<T>): Promise<T> {
  const scope = captureSessionScope();
  signal?.throwIfAborted();
  if (free > 0) free--;
  else {
    await new Promise<void>((resolve, reject) => {
      const start = () => {
        signal?.removeEventListener("abort", cancel);
        resolve();
      };
      const cancel = () => {
        waiting.splice(waiting.indexOf(start), 1);
        reject(signal!.reason);
      };
      waiting.push(start);
      signal?.addEventListener("abort", cancel, { once: true });
    });
  }
  try {
    // The slot can be granted just before cancellation/session invalidation,
    // while this continuation is still queued. Recheck before any dispatch.
    signal?.throwIfAborted();
    return await scope.run(task);
  } finally {
    const next = waiting.shift();
    if (next) next();
    else free++;
  }
}

export const recordFilesQuery = (collection: string, id: string, field: string) =>
  queryOptions({
    queryKey: ["records", collection, "files", id, field],
    queryFn: ({ signal }) => pooled(signal, () => listRecordFiles(collection, id, field, signal)),
    staleTime: 60_000,
  });

const tokenLifetimeMax = 15 * 60_000;

/**
 * When a file token stops working (ms since epoch), read from its signed payload (internal/filestore/service.go
 * signDownloadToken: ... 8-byte big-endian expiry in seconds, then a 32-byte HMAC); undefined when unreadable.
 */
export function tokenExpiry(token: string): number | undefined {
  try {
    const bytes = Uint8Array.from(atob(token.replaceAll("-", "+").replaceAll("_", "/")), (char) => char.charCodeAt(0));
    if (bytes.length < 16 + 16 + 1 + 8 + 32) return undefined;
    return Number(new DataView(bytes.buffer).getBigUint64(bytes.length - 32 - 8)) * 1000;
  } catch {
    return undefined;
  }
}

/** How long a thumbnail URL stays usable after it was fetched: a public URL always, a token URL until shortly before it expires. */
export function thumbnailLifetime(url: string | undefined, fetchedAt: number): number {
  const token = url && new URL(url, "http://local").searchParams.get("token");
  if (!token) return Infinity;
  const expires = tokenExpiry(token);
  // 30 s of slack for clock skew; an unreadable token gets the old fixed minute (FileThumb re-mints on a failed image).
  const left = expires === undefined ? 60_000 : expires - fetchedAt - 30_000;
  return Math.max(0, Math.min(left, tokenLifetimeMax));
}

/** A same-origin URL for one file variant: the public URL when the field is public, else a short-lived token URL. */
export const fileUrlQuery = (file: StoredFile, variant: "original" | "thumbnail") =>
  queryOptions({
    queryKey: ["file-url", file.id, variant],
    queryFn: async ({ signal }) =>
      !file.protected && file.publicUrl ? publicFileURL(file.id, variant === "original" ? undefined : variant) : fileURL(file.id, await pooled(signal, () => mintFileToken(file.id, variant)), variant),
    // A thumbnail keeps its token (and so the browser's cached image) for the token's life; a preview or download mints on every open.
    staleTime: variant === "original" ? 0 : (query) => thumbnailLifetime(query.state.data, query.state.dataUpdatedAt),
    gcTime: variant === "original" ? 0 : tokenLifetimeMax,
  });

/** A record's change history, newest first. Mutations of the record refresh it through the ["records", collection] prefix. */
export const recordHistoryQuery = (collection: string, id: string) =>
  infiniteQueryOptions({
    queryKey: ["records", collection, "history", id] as const,
    queryFn: ({ pageParam, signal }) => listRecordHistory(collection, id, { before: pageParam }, signal),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (page) => page.nextBefore,
  });
