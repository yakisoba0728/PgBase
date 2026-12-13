import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Searchbar } from "../components/Field";
import {
  RiAddLine,
  RiArrowUpDoubleLine,
  RiCloseLine,
  RiDeleteBinLine,
  RiDownload2Line,
  RiFilterLine,
  RiInboxLine,
  RiQuestionLine,
} from "@remixicon/react";
import type { Collection } from "../api/collections";
import { ApiError, captureSessionScope } from "../api/http";
import { deleteRecord, deleteRecordsBatch, listRecords, type RecordData, type RecordPage } from "../api/records";
import { errorText, markStale, windowOpen, windowShifted } from "../app/queries";
import { Button, IconButton, RefreshButton } from "../components/Button";
import { ConfirmDialog } from "../components/Dialog";
import { Dropdown, DropdownItem } from "../components/Popover";
import { EmptyState, LoadMore, WindowNotice } from "../components/Feedback";
import { JobProgress } from "../components/JobProgress";
import { QueryView, useHeld } from "../components/QueryView";
import { TableScroll } from "../components/Table";
import { Popover } from "../components/Popover";
import { SplitView } from "../components/SplitView";
import { toast } from "../components/Toast";
import { ValuePeek, type Peek } from "../components/ValuePeek";
import { hasMessage, useT, type Translate } from "../i18n";
import { settingsQuery } from "../system/queries";
import { collectAll, deleteAll, exportGroups, RecordExport, recordExportName, uniqueRecords, walkRecordPages } from "./bulk";
import { downloadBlob } from "../app/download";
import { ColumnSettings } from "./ColumnSettings";
import { useColumnPrefs } from "./columns";
import { collectionsQuery, countText, recordsListQuery, removeFromLists } from "./queries";
import { RecordEditor } from "./RecordEditor";
import { RecordImportDialog } from "./RecordImportDialog";
import { RecordsTable } from "./RecordsTable";
import { buildFilter, useRecordsUrl } from "./useRecordsUrl";
import "../styles/records.css";

const listKey = (collection: string) => ["records", collection, "list"];

/** Header actions of the Records tab. */
export function RecordsActions({ collection }: { collection: Collection }) {
  const t = useT();
  const url = useRecordsUrl();
  return (
    <>
      {/* Reset, not invalidate: refetching every loaded page of a long list would cost hundreds of requests. */}
      <RefreshButton queryKey={listKey(collection.name)} reset />
      {collection.type !== "view" && (
        <Button size="sm" icon={RiAddLine} data-new onClick={url.create}>{t("records.new")}</Button>
      )}
    </>
  );
}

/** Text for a rejected filter or sort, from the server's validation code. */
function queryProblem(t: Translate, error: unknown): string | null {
  if (!(error instanceof ApiError) || error.code !== "validation_failed" || !error.details || typeof error.details !== "object") return null;
  const details = error.details as Record<string, string[] | undefined>;
  const part = details.filter ? "filter" : details.sort ? "sort" : null;
  if (!part) return null;
  const code = details[part]![0];
  const key = `query.${code}`;
  return `${t(part === "filter" ? "query.filterRejected" : "query.sortRejected")} ${hasMessage(key) ? t(key) : code}`;
}

type ExportSelection = { ids: string[]; kind: "selected" | "loaded" } | { kind: "all"; filter: string; sort: string };

/** A bulk delete or export in progress, or its outcome when it needs attention (a clean finish is a toast). */
interface BulkTask {
  kind: "delete" | "export";
  state: "running" | "failed" | "attention";
  detail: string;
  done?: number;
  total?: number;
  error?: string;
  /** Delete: the ids that failed, for "Retry failed". */
  failed?: string[];
  /** Retrying confirmed failures cannot settle an earlier request whose response was lost. */
  unconfirmedCount?: number;
  matchFilter?: string;
  /** Export: bytes already written and the original scope to retry. */
  exportJob?: { file: RecordExport; selection: ExportSelection };
  abort: AbortController;
}

// Both walks stop here: 100 pages of 200 rows.
const maxPages = 100;

const examples = ["title ~ 'draft'", "published = true && score >= 10", "created_at > '2026-01-01T00:00:00Z'", "name:lower = 'ada'", "author = '<id>'"];

/** The Records tab: filterable, sortable, windowed grid with cursor paging, bulk actions and the split detail pane. */
export function RecordsView({ collection }: { collection: Collection }) {
  const t = useT();
  const url = useRecordsUrl();
  const queryClient = useQueryClient();
  const catalog = useQuery(collectionsQuery).data ?? [];
  const columns = useColumnPrefs(collection);
  const list = recordsListQuery(collection, url.filter, url.sort, columns.visible);
  const records = useHeld(useInfiniteQuery(list), collection.name);
  const shifted = windowShifted(records.data);
  const autoPage = !records.isHeld && windowOpen(records.data);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [confirmBulk, setConfirmBulk] = useState<{ source: string[] | { filter: string }; title: string; message: string } | null>(null);
  const [task, setTask] = useState<BulkTask | null>(null);
  const running = task?.state === "running";
  // Leaving the screen stops a bulk task from issuing further requests.
  const taskAbort = useRef<AbortController | null>(null);
  const left = useRef(false);
  const openRecord = useRef(url.record);
  openRecord.current = url.record;
  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
      taskAbort.current?.abort();
    };
  }, []);
  // "All matching" is pinned to the filter it was chosen under, so a filter change can never widen it.
  const scopeFilter = buildFilter(url.filter, collection.fields);
  const [matchScope, setMatchScope] = useState<string | null>(null);
  const [peek, setPeek] = useState<Peek | null>(null);
  const [scrolled, setScrolled] = useState(false);
  const filterInput = useRef<HTMLInputElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  // Typed text is applied on submit; it follows URL changes from elsewhere (clear, history).
  const [text, setText] = useState(url.filter);
  useEffect(() => setText(url.filter), [url.filter]);
  const items = useMemo(() => uniqueRecords(records.data?.pages.flatMap((page) => page.items) ?? []), [records.data]);
  const readOnly = collection.type === "view";

  // Loads the next page when the user scrolls near the end; the button stays for keyboard users.
  const { hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage } = records;
  useEffect(() => {
    const element = scroller.current;
    if (!element) return;
    const onScroll = () => {
      setScrolled(element.scrollTop > 1200);
      if (autoPage && hasNextPage && !isFetchingNextPage && !isFetchNextPageError && element.scrollHeight - element.scrollTop - element.clientHeight < 800) void fetchNextPage();
    };
    element.addEventListener("scroll", onScroll, { passive: true });
    return () => element.removeEventListener("scroll", onScroll);
  }, [autoPage, hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage]);

  const select = useCallback(
    (ids: string[], checked: boolean) => {
      if (records.isHeld) return;
      setMatchScope(null);
      setSelected((previous) => {
        const next = new Set(previous);
        ids.forEach((id) => (checked ? next.add(id) : next.delete(id)));
        return next;
      });
    },
    [records.isHeld],
  );
  const onPeek = useCallback((label: string, text: string, anchor: HTMLElement) => setPeek({ label, text, anchor }), []);

  const start = (kind: BulkTask["kind"], detail: string, exportJob?: BulkTask["exportJob"]) => {
    const abort = new AbortController();
    taskAbort.current = abort;
    setTask({ kind, state: "running", detail, abort, exportJob });
    return abort;
  };

  /** Deletes the given ids, or every record matching `filter` (ids collected first: cursors expire, and deleting while paging would skip rows). */
  const runDelete = async (source: string[] | { filter: string }, matchFilter = Array.isArray(source) ? undefined : source.filter, priorUnconfirmed = 0) => {
    const scope = captureSessionScope();
    const withWarning = (detail: string) => priorUnconfirmed ? `${detail} ${t("records.deleteUnconfirmed", { count: priorUnconfirmed })}` : detail;
    const abort = start("delete", withWarning(t("records.deleteStarting")));
    const progress = (patch: Pick<BulkTask, "detail" | "done" | "total">) =>
      setTask((current) => current?.abort === abort ? { ...current, ...patch, detail: withWarning(patch.detail) } : current);
    let ids: string[];
    let capped = false;
    let batchSize: number;
    try {
      if (Array.isArray(source)) ids = source;
      else {
        const found = await collectAll((cursor) => scope.run(() => listRecords(collection.name, { filter: source.filter || undefined, fields: "id", cursor, limit: 200, signal: abort.signal })), maxPages, {
          signal: abort.signal,
          onPage: (rows) => progress({ detail: t("records.deleteFinding", { count: rows.length }) }),
        });
        ids = found.items.map((record) => record.id);
        capped = !found.complete;
      }
      abort.signal.throwIfAborted();
      batchSize = await scope.run(() => queryClient.fetchQuery(settingsQuery).then((settings) => (settings.batch.enabled ? settings.batch.maxRequests : 0), () => 0));
    } catch (error) {
      setTask(abort.signal.aborted ? null : { kind: "delete", state: "failed", detail: withWarning(t("records.deleteNotStarted")), error: errorText(t, error), abort });
      return;
    }
    const total = ids.length;
    progress({ detail: t("records.deleteProgress", { done: 0, total }), done: 0, total });
    const outcome = await deleteAll(ids, {
      batchSize,
      batch: (chunk) => scope.run(() => deleteRecordsBatch(collection.name, chunk, matchFilter, abort.signal)),
      one: (id) => scope.run(() => deleteRecord(collection.name, id, { matchFilter, retrySignal: abort.signal })),
      signal: abort.signal,
      onProgress: (done, failed) => progress({ done, detail: failed ? t("records.deleteProgressFailed", { done, total, failed }) : t("records.deleteProgress", { done, total }) }),
    });
    // An old run must not edit a replacement session's list cache or navigate it.
    try { scope.check(); } catch { setTask(null); return; }
    // The safety net a useMutation gets from the MutationCache: cascades and set_null in other collections, views and the
    // Users list changed too. First, so this collection's own list update below stays fresh.
    const { failed, stopped, unconfirmed } = outcome;
    const unconfirmedCount = priorUnconfirmed + unconfirmed.length;
    if (outcome.deleted.length || unconfirmed.length) void markStale(queryClient);
    // A lost response can follow a commit. Read the list afresh instead of guessing which ids to remove.
    if (Array.isArray(source) && !unconfirmed.length) removeFromLists(queryClient, collection.name, outcome.deleted);
    else void queryClient.resetQueries({ queryKey: listKey(collection.name) });
    // Filtered failures live in the guarded retry action, outside the ordinary selection.
    setSelected((previous) => {
      const next = new Set(previous);
      if (matchFilter) ids.forEach((id) => next.delete(id));
      else outcome.failed.forEach((id) => next.add(id));
      outcome.deleted.forEach((id) => next.delete(id));
      unconfirmed.forEach((id) => next.delete(id));
      return next;
    });
    setMatchScope(null);
    // The record open now, not at the start: another may have been opened meanwhile, or the screen left.
    const open = openRecord.current;
    if (!left.current && open && outcome.deleted.includes(open)) url.close();
    if (!failed.length && !unconfirmedCount && !stopped && !capped) {
      if (outcome.deleted.length) toast(t("records.deleted", { count: outcome.deleted.length }));
      setTask(null);
      return;
    }
    const detail = [
      !failed.length && !stopped && outcome.deleted.length && t("records.deleted", { count: outcome.deleted.length }),
      failed.length && t("records.deletePartial", { done: outcome.deleted.length, failed: failed.length }),
      unconfirmedCount && t("records.deleteUnconfirmed", { count: unconfirmedCount }),
      stopped && t("records.deleteStopped", { done: outcome.deleted.length, rest: total - outcome.deleted.length - failed.length - unconfirmed.length }),
      capped && t("records.deleteCapped", { count: total }),
    ].filter(Boolean).join(" ");
    // Left the screen mid-run: the progress panel is gone, so the outcome must not read as a clean finish.
    if (left.current) toast(detail, "danger");
    const hasError = failed.length > 0 || unconfirmed.length > 0;
    setTask({ kind: "delete", state: hasError ? "failed" : "attention", detail, done: outcome.deleted.length, total: priorUnconfirmed ? undefined : total, error: hasError ? errorText(t, outcome.reason) : undefined, failed, matchFilter, unconfirmedCount, abort });
  };

  const onFilter = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    url.setFilter(text);
  };

  const chosen = records.isHeld ? [] : items.filter((record) => selected.has(record.id));
  const count = chosen.length;
  const matchingAll = !records.isHeld && !readOnly && matchScope === scopeFilter;
  const firstSeen = useRef<{ key: string; stats: Pick<RecordPage, "totalItems" | "totalCapped"> }>(undefined);
  const identity = JSON.stringify(list.queryKey);
  if (!records.isHeld && records.data && !shifted) {
    const { totalItems, totalCapped } = records.data.pages[0];
    firstSeen.current = { key: identity, stats: { totalItems, totalCapped } };
  }
  const first = firstSeen.current?.key === identity ? firstSeen.current.stats : undefined;
  const total = first?.totalItems === undefined ? undefined : `${first.totalItems.toLocaleString()}${first.totalCapped ? "+" : ""}`;
  const loaded = countText(t, items.length, records.hasNextPage || shifted, first);
  const problem = records.isError ? queryProblem(t, records.error) : null;

  const runExport = async (selection: ExportSelection = { kind: "all", filter: scopeFilter, sort: url.sort }) => {
    const scope = captureSessionScope();
    const file = RecordExport.forCollection(collection);
    const exportJob = { file, selection };
    const abort = start("export", t("records.exportProgress", { count: 0 }), exportJob);
    try {
      const append = (rows: RecordData[], total?: number) => {
        const fits = file.append(rows);
        const done = file.count;
        setTask((current) => {
          if (current?.abort !== abort) return current;
          // A live collection may grow past the first page's count while it is being exported.
          const expected = current.total ?? total;
          return { ...current, done, total: expected !== undefined && done <= expected ? expected : undefined, detail: t("records.exportProgress", { count: done }) };
        });
        return fits;
      };
      let complete = false;
      if (selection.kind !== "all") {
        // The grid may have projected hidden fields away. Fetch complete versions of
        // the exact IDs selected, in groups small enough for the filter and response limits.
        complete = true;
        for (const { ids, filter } of exportGroups(selection.ids)) {
          const found = await collectAll((cursor) => scope.run(() => listRecords(collection.name, { filter, cursor, limit: ids.length, signal: abort.signal })), ids.length, { signal: abort.signal });
          abort.signal.throwIfAborted();
          const byID = new Map(found.items.map((item) => [item.id, item]));
          if (!found.complete || ids.some((id) => !byID.has(id))) complete = false;
          if (!append(ids.flatMap((id) => byID.get(id) ?? []), selection.ids.length)) {
            complete = false;
            break;
          }
        }
      } else {
        complete = await walkRecordPages(
          (cursor) => scope.run(() => listRecords(collection.name, { filter: selection.filter || undefined, sort: selection.sort || undefined, cursor, limit: 200, total: cursor ? undefined : true, signal: abort.signal })),
          maxPages, abort.signal, (rows, page) => append(rows, page.totalCapped ? undefined : page.totalItems),
        );
      }
      abort.signal.throwIfAborted();
      scope.check();
      downloadBlob(recordExportName(collection.name, selection.kind, !complete), file.blob());
      if (complete) {
        setTask(null);
        toast(t("records.exported", { count: file.count }));
      } else setTask({ kind: "export", state: "attention", detail: t("records.exportedPartial", { count: file.count }), abort });
    } catch (error) {
      // Stop already saved the progress panel. Its late rejection must not clear a subsequent job.
      if (abort.signal.aborted || taskAbort.current !== abort) return;
      if (error instanceof ApiError && error.code === "session_changed") { setTask(null); return; }
      setTask({ kind: "export", state: "failed", detail: t("records.exportStopped", { count: file.count }), error: errorText(t, error), exportJob, abort });
    }
  };

  const exportRows = (rows: RecordData[], kind: "selected" | "loaded") => {
    if (running || records.isHeld) return;
    if (list.queryKey[3].fields) {
      void runExport({ ids: rows.map((row) => row.id), kind });
      return;
    }
    const file = RecordExport.forCollection(collection);
    const complete = file.append(rows);
    downloadBlob(recordExportName(collection.name, kind, !complete), file.blob());
    if (!complete) toast(t("records.exportedPartial", { count: file.count }), "danger");
  };

  const exportJob = task?.exportJob;
  const taskView = task && (
    <JobProgress
      title={t(task.kind === "delete" ? "records.deleteTask" : "records.exportTask")}
      state={task.state}
      detail={task.detail}
      done={task.done}
      total={task.total}
      error={task.error}
      action={
        <div className="records-task-actions">
          {running ? (
            <Button size="sm" variant="secondary" onClick={() => {
              task.abort.abort();
              if (task.kind === "export") {
                const done = exportJob?.file.count ?? 0;
                setTask(done ? { ...task, state: "attention", done, detail: t("records.exportStopped", { count: done }) } : null);
              }
            }}>{t("records.stop")}</Button>
          ) : (
            <>
              {task.failed && task.failed.length > 0 && <Button size="sm" variant="secondary" onClick={() => void runDelete(task.failed!, task.matchFilter, task.unconfirmedCount)}>{t("records.retryFailed", { count: task.failed.length })}</Button>}
              {exportJob && <Button size="sm" variant="secondary" onClick={() => void runExport(exportJob.selection)}>{t("common.retry")}</Button>}
              {exportJob && exportJob.file.count > 0 && <Button size="sm" variant="transparent" onClick={() => downloadBlob(recordExportName(collection.name, exportJob.selection.kind, true), exportJob.file.blob())}>{t("records.savePartial", { count: exportJob.file.count })}</Button>}
              <IconButton label={t("common.dismiss")} icon={RiCloseLine} onClick={() => setTask(null)} />
            </>
          )}
        </div>
      }
    />
  );

  const toolbar = (
    <div className="toolbar records-toolbar">
      <form role="search" onSubmit={onFilter}>
        <Searchbar size="sm"
          label={t("records.filter")}
          icon={RiFilterLine}
          mono
          primary
          inputRef={filterInput}
          value={text}
          onChange={(event) => {
            setText(event.target.value);
            if (!event.target.value) url.setFilter("", true);
          }}
          invalid={Boolean(problem)}
          aria-describedby={problem ? "records-filter-problem" : undefined}
          placeholder={t("records.filterPlaceholder")}
          onKeyDown={(event) => {
            if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
              event.preventDefault();
              event.currentTarget.form?.requestSubmit();
            }
          }}
        >
          <Popover label={t("records.filterHelp")} icon={RiQuestionLine} buttonClassName="icon-btn icon-btn-xs" className="filter-help">
            {() => (
              <>
                <p className="filter-help-intro">{t("records.filterHelpText")}</p>
                <ul>
                  {examples.map((example) => (
                    <li key={example}>
                      <button
                        type="button"
                        className="mono"
                        onClick={() => {
                          setText(example);
                          filterInput.current?.focus();
                        }}
                      >
                        {example}
                      </button>
                    </li>
                  ))}
                </ul>
                <p className="txt-hint">{t("records.filterOps")}</p>
              </>
            )}
          </Popover>
        </Searchbar>
      </form>
      {(count > 0 || matchingAll) && !readOnly ? (
        <div className="toolbar-selection">
          <span>{matchingAll ? (total ? t("records.matchingSelected", { total }) : t("records.matchingSelectedUnknown")) : t("records.selected", { count })}</span>
          {!matchingAll && count === items.length && records.hasNextPage && (
            <Button size="sm" variant="transparent" onClick={() => setMatchScope(scopeFilter)}>{total ? t("records.selectMatching", { total }) : t("records.selectMatchingUnknown")}</Button>
          )}
          <Button size="sm" variant="transparent" onClick={() => {
            setSelected(new Set());
            setMatchScope(null);
          }}>{t("records.clearSelection")}</Button>
          <Button size="sm" variant="danger" icon={RiDeleteBinLine} disabled={running} onClick={() => setConfirmBulk({
            source: matchingAll ? { filter: scopeFilter } : chosen.map((record) => record.id),
            title: matchingAll ? (total ? t("records.deleteMatchingTitle", { total }) : t("records.deleteMatchingTitleUnknown")) : t("records.deleteManyTitle", { count }),
            message: matchingAll ? (scopeFilter ? t("records.deleteMatchingText", { filter: url.filter }) : t("records.deleteEverythingText")) : t("records.deleteManyText"),
          })}>{t("common.delete")}</Button>
        </div>
      ) : (
        <span className="toolbar-count">{records.data ? loaded : ""}</span>
      )}
      <ColumnSettings available={columns.available} prefs={columns.prefs} onChange={columns.save} />
      <Dropdown label={running && task?.kind === "export" ? t("records.exporting") : t("records.export")} icon={RiDownload2Line} heading={t("records.exportJson")}>
        {/* With every matching record selected, "All matching records" below is the selection. */}
        {count > 0 && !matchingAll && <DropdownItem onSelect={() => exportRows(chosen, "selected")}>{t("records.exportSelected", { count })}</DropdownItem>}
        <DropdownItem onSelect={() => exportRows(items, "loaded")}>{t("records.exportLoaded", { count: items.length })}</DropdownItem>
        <DropdownItem onSelect={() => !running && void runExport()}>{t("records.exportAll")}</DropdownItem>
      </Dropdown>
      {!readOnly && <RecordImportDialog collection={collection} disabled={running} />}
    </div>
  );

  const listView = (
    <>
      {toolbar}
      {problem && (
        <p id="records-filter-problem" className="records-problem" role="alert">
          {problem}
          <Button size="sm" variant="transparent" onClick={url.clearQuery}>{t("records.clearFilter")}</Button>
        </p>
      )}
      {taskView}
      {shifted && !records.isHeld && (
        <WindowNotice action={t("records.toStart")} onReset={() => {
          scroller.current?.scrollTo({ top: 0 });
          void queryClient.resetQueries({ queryKey: list.queryKey, exact: true });
        }}>{t("records.shifted", { count: items.length })}</WindowNotice>
      )}
      <div className="records-body">
      <TableScroll className="records-scroll" ref={scroller}>
        {problem && !records.data ? (
          <EmptyState icon={RiFilterLine}>{t("records.fixFilter")}</EmptyState>
        ) : (
          <QueryView
            query={records}
            isEmpty={() => items.length === 0}
            empty={
              <EmptyState
                icon={RiInboxLine}
                // The header's "New record" stays the one create action (and the "n" shortcut).
                action={url.filter && <Button size="sm" variant="secondary" onClick={() => url.setFilter("")}>{t("records.clearFilter")}</Button>}
              >
                {url.filter ? t("records.noMatch") : t("records.empty")}
              </EmptyState>
            }
          >
            {() => (
              <>
                <RecordsTable
                  collection={collection}
                  catalog={catalog}
                  columns={columns.visible}
                  records={items}
                  sort={url.sort}
                  onSort={url.toggleSort}
                  openId={url.record}
                  onOpen={url.open}
                  selected={selected}
                  onSelect={select}
                  scroller={scroller}
                  onPeek={onPeek}
                />
                <LoadMore query={records} auto={autoPage} />
              </>
            )}
          </QueryView>
        )}
      </TableScroll>
        {scrolled && (
          <IconButton className="icon-btn-raised to-top" label={t("records.toTop")} icon={RiArrowUpDoubleLine} onClick={() => scroller.current?.scrollTo({ top: 0 })} />
        )}
      </div>
      <ValuePeek peek={peek} onClose={() => setPeek(null)} />
      <ConfirmDialog
        open={confirmBulk !== null}
        title={confirmBulk?.title ?? ""}
        message={confirmBulk?.message}
        confirmLabel={t("common.delete")}
        danger
        typed={{ phrase: collection.name, label: t("common.typeToConfirm", { name: collection.name }) }}
        onConfirm={() => {
          if (!confirmBulk || running) return;
          setConfirmBulk(null);
          void runDelete(confirmBulk.source);
        }}
        onCancel={() => setConfirmBulk(null)}
      />
    </>
  );

  const paneOpen = url.record !== null || (url.creating && !readOnly);
  return (
    <SplitView
      list={listView}
      paneLabel={t("records.detail")}
      onClose={url.close}
      pane={paneOpen ? <RecordEditor key={url.record ?? "new"} collection={collection} recordId={url.record} onClose={url.close} onCreated={url.open} onCreate={url.create} /> : null}
    />
  );
}
