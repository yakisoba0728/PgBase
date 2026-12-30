import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { RiCloseLine } from "@remixicon/react";
import type { Collection } from "../api/collections";
import { ApiError, captureSessionScope } from "../api/http";
import { deleteRecord, deleteRecordsBatch, listRecords, type RecordData } from "../api/records";
import { downloadBlob } from "../app/download";
import { errorText, markStale } from "../app/queries";
import { Button, IconButton } from "../components/Button";
import { JobProgress } from "../components/JobProgress";
import { toast } from "../components/Toast";
import { useT } from "../i18n";
import { settingsQuery } from "../system/queries";
import { collectAll, deleteAll, exportGroups, RecordExport, recordExportName, walkRecordPages, type DeleteOutcome } from "./bulk";
import { recordListKey, removeFromLists } from "./queries";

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

interface RecordTaskOptions {
  collection: Collection;
  record: string | null;
  close: () => void;
  projected: boolean;
  held: boolean;
  onDeleted: (ids: string[], filtered: boolean, outcome: DeleteOutcome) => void;
}

/** Keep the scope captured at confirmation throughout a task and any retries.
 * Only the current editor and row selection can change while the request runs. */
export function useRecordTasks({ collection, record, close, projected, held, onDeleted }: RecordTaskOptions) {
  const t = useT();
  const queryClient = useQueryClient();
  const [task, setTask] = useState<BulkTask | null>(null);
  const running = task?.state === "running";
  // Leaving the screen stops a bulk task from issuing further requests.
  const taskAbort = useRef<AbortController | null>(null);
  const left = useRef(false);
  const openRecord = useRef(record);
  openRecord.current = record;
  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
      taskAbort.current?.abort();
    };
  }, []);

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
    else void queryClient.resetQueries({ queryKey: recordListKey(collection.name) });
    onDeleted(ids, Boolean(matchFilter), outcome);
    // The record open now, not at the start: another may have been opened meanwhile, or the screen left.
    const open = openRecord.current;
    if (!left.current && open && outcome.deleted.includes(open)) close();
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

  const runExport = async (selection: ExportSelection) => {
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
    if (running || held) return;
    if (projected) {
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

  return { running, exporting: running && task.kind === "export", taskView, runDelete, runExport, exportRows };
}
