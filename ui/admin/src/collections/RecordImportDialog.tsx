import { recordListKey } from "./queries";
import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RiUploadLine } from "@remixicon/react";
import type { Collection } from "../api/collections";
import { ApiError, captureSessionScope } from "../api/http";
import { sendRecordBatch, type RecordData } from "../api/records";
import { downloadBlob } from "../app/download";
import { formatBytes } from "../app/format";
import { errorText, markStale } from "../app/queries";
import { Button, FileButton } from "../components/Button";
import { TaskDialog } from "../components/Dialog";
import { Notice } from "../components/Feedback";
import { Field } from "../components/Field";
import { JobProgress } from "../components/JobProgress";
import { toast } from "../components/Toast";
import { hasMessage, useT, type MessageKey, type Translate } from "../i18n";
import { settingsQuery } from "../system/queries";
import { RecordExport } from "./bulk";
import {
  batchRefused,
  countChunks,
  decodeImportFile,
  importFileLimit,
  importLimits,
  planImport,
  planProblems,
  readImportFile,
  runImport,
  type BatchLimits,
  type ImportFailure,
  type ImportFile,
  type ImportMode,
  type ImportProblem,
  type ImportProblemCode,
} from "./recordImport";

const problemKeys: Record<ImportProblemCode, MessageKey> = {
  invalid_json: "records.importProblem.invalid_json",
  not_array: "records.importProblem.not_array",
  empty: "records.importProblem.empty",
  not_object: "records.importProblem.not_object",
  invalid_id: "records.importProblem.invalid_id",
  id_required: "records.importProblem.id_required",
  duplicate_id: "records.importProblem.duplicate_id",
  unknown_field: "records.importProblem.unknown_field",
  type_mismatch: "records.importProblem.type_mismatch",
  missing_id: "records.importProblem.missing_id",
  row_too_large: "records.importProblem.row_too_large",
};
// The preview lists this many problems; the count covers the rest.
const problemsShown = 20;

function problemText(t: Translate, problem: ImportProblem, collection: Collection, limits?: BatchLimits): string {
  const type = problem.field ? collection.fields.find((field) => field.name === problem.field)?.type ?? "" : "";
  const message = t(problemKeys[problem.code], { type, limit: limits ? formatBytes(limits.maxBodyBytes) : "" });
  if (problem.row === undefined) return message;
  const row = problem.row + 1;
  return problem.field ? t("records.importProblemAtField", { row, field: problem.field, message }) : t("records.importProblemAt", { row, message });
}

/** A refused chunk's reason, with the server's per-field codes when it sent them. */
export function failureText(t: Translate, error: unknown): string {
  const base = errorText(t, error);
  if (!(error instanceof ApiError) || !error.details || typeof error.details !== "object" || Array.isArray(error.details)) return base;
  const fields = Object.entries(error.details as Record<string, unknown>)
    .filter((entry): entry is [string, string[]] => Array.isArray(entry[1]))
    .map(([field, codes]) => `${field}: ${codes.map((code) => { const key = `validation.${code}`; return hasMessage(key) ? t(key) : code; }).join(", ")}`);
  return fields.length ? `${base} ${fields.join("; ")}` : base;
}

/** crypto.getRandomValues, unlike randomUUID, also works on a plain-HTTP admin origin. */
const importKey = () => `pgbase-import-${Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("")}`;

interface Loaded {
  name: string;
  file: ImportFile;
  /** Prefix of every create's Idempotency-Key, fixed for this loaded file so a resent chunk replays. */
  key: string;
}

/** The toolbar's "Import JSON" action: picks a records export and opens its preview. */
export function RecordImportDialog({ collection, disabled }: { collection: Collection; disabled?: boolean }) {
  const t = useT();
  const [loaded, setLoaded] = useState<Loaded | null>(null);
  const [busy, setBusy] = useState(false);
  // Closing is refused while a chunk is being sent; the panel reports whether one is.
  const running = useRef(false);

  const pick = async ([picked]: File[]) => {
    if (!picked) return;
    if (picked.size > importFileLimit) {
      toast(t("records.importTooLarge", { limit: formatBytes(importFileLimit) }), "danger");
      return;
    }
    setBusy(true);
    try {
      const file = readImportFile(decodeImportFile(new Uint8Array(await picked.arrayBuffer())), collection);
      setLoaded({ name: picked.name, file, key: importKey() });
    } catch {
      toast(t("records.importUnreadable"), "danger");
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <FileButton size="sm" icon={RiUploadLine} accept="application/json,.json" disabled={disabled || busy} title={t("records.importHint")} onFiles={(files) => void pick(files)}>
        {t("records.import")}
      </FileButton>
      <TaskDialog open={loaded !== null} title={t("records.importTitle", { name: collection.name })} onClose={() => { if (!running.current) setLoaded(null); }}>
        {loaded && <ImportPanel key={loaded.key} collection={collection} loaded={loaded} running={running} onClose={() => setLoaded(null)} />}
      </TaskDialog>
    </>
  );
}

interface RunState {
  state: "running" | "failed" | "attention" | "done";
  /** The next row to process. */
  next: number;
  error?: string;
}

/** A row in the report: a failed request, and whether the operator chose to skip it. */
interface Report extends ImportFailure {
  skipped: boolean;
  unconfirmed: boolean;
  firstSentAt: number;
}

// Matches the create receipt lifetime in internal/recordops/idempotency.go.
const receiptLifetime = 24 * 60 * 60 * 1000;

function ImportPanel({ collection, loaded, running, onClose }: { collection: Collection; loaded: Loaded; running: { current: boolean }; onClose: () => void }) {
  const t = useT();
  const queryClient = useQueryClient();
  const settings = useQuery(settingsQuery);
  const { file } = loaded;
  const total = file.rows.length;
  const [mode, setMode] = useState<ImportMode>("create");
  const [start, setStart] = useState("1");
  const [run, setRun] = useState<RunState | null>(null);
  const [report, setReportState] = useState<Report[]>([]);
  const [replayExpired, setReplayExpired] = useState(false);
  // A run started right after a skip must see that skip, not the report of the render that started it.
  const reportNow = useRef<Report[]>([]);
  const setReport = (next: Report[]) => {
    reportNow.current = next;
    setReportState(next);
  };
  // Rows saved by every run of this dialog, for the closing toast.
  const savedRows = useRef(0);
  // Only confirmed writes advance the beginning of a batch whose response was lost.
  const lastReport = report.at(-1);
  const pending = lastReport?.unconfirmed ? lastReport : undefined;
  const unconfirmedEnd = pending?.to ?? 0;
  const abort = useRef<AbortController | null>(null);
  const left = useRef(false);
  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
      abort.current?.abort();
    };
  }, []);

  // A refetch keeps the old data in the cache, even on error. Do not preview or send with those limits.
  const batch = settings.isSuccess && settings.fetchStatus === "idle" ? settings.data.batch : undefined;
  // A JSON batch is capped below batch.maxBodyBytes (which sizes multipart bodies), so chunks use the smaller cap.
  const limits = useMemo(() => batch ? importLimits(batch) : undefined, [batch]);
  const plan = useMemo(() => (file.problemCount === 0 ? planImport(file, collection.name, mode, loaded.key) : null), [file, collection.name, mode, loaded.key]);
  const startRow = Number(start);
  const startValid = Number.isInteger(startRow) && startRow >= 1 && startRow <= total;
  const first = run?.state === "done" ? total : startValid ? startRow - 1 : 0;
  const extra = useMemo(() => plan && limits ? planProblems(file, plan, mode, limits, first) : { problems: [], count: 0 }, [file, plan, mode, limits, first]);
  const problems = [...file.problems, ...extra.problems];
  const problemCount = file.problemCount + extra.count;
  const isRunning = run?.state === "running";
  running.current = isRunning;
  // planProblems reports in file order, even when the preview is capped. A later oversized row
  // must not prevent us from settling a request whose response was lost.
  const firstProblem = extra.problems[0];
  const oversized = firstProblem?.code === "row_too_large";
  const replayOnly = pending !== undefined && !replayExpired && oversized && (firstProblem.row ?? -1) >= pending.to;
  const canBegin = (from: number) => {
    if (!plan || !limits || !batch?.enabled || isRunning) return false;
    if (!Number.isInteger(from) || from < 0 || from >= total) return false;
    if (pending && (from !== pending.from || replayExpired)) return false;
    if (from === first) return problemCount === 0 || replayOnly;
    // A skip starts after the refused chunk. Recheck that suffix when the full retry would fail.
    return (from > first && problemCount === 0) || planProblems(file, plan, mode, limits, from).count === 0;
  };
  const ready = startValid && canBegin(first);
  const skippedRows = report.filter((entry) => entry.skipped);
  const skippedCount = skippedRows.reduce((sum, entry) => sum + entry.to - entry.from, 0);

  /** An ETag change remounts the editor. Only its own explicit reload can preserve unsaved edits. */
  const refresh = () => {
    void markStale(queryClient);
    void queryClient.resetQueries({ queryKey: recordListKey(collection.name) });
    void queryClient.invalidateQueries({
      queryKey: ["records", collection.name],
      predicate: (query) => query.queryKey[2] !== "list" && query.queryKey[2] !== "one",
    });
  };

  const begin = async (from: number) => {
    if (!plan || !limits || !canBegin(from) || running.current) return;
    const scope = captureSessionScope();
    const controller = new AbortController();
    abort.current = controller;
    running.current = true;
    setRun({ state: "running", next: from });
    const skipped = reportNow.current.filter((entry) => entry.skipped);
    const remaining = (next: number) => pending && next < pending.to ? { ...pending, from: next } : undefined;
    let at = from;
    let firstSentAt = 0;
    const expired = new Error("Import receipt expired");
    const outcome = await runImport(plan, from, {
      limits,
      unconfirmedEnd,
      signal: controller.signal,
      send: (requests) => {
        const now = Date.now();
        firstSentAt = pending && at < pending.to ? pending.firstSentAt : now;
        // Recheck every split retry, including after a suspended tab resumes.
        if (mode === "create" && now - firstSentAt >= receiptLifetime) throw expired;
        return scope.run(() => sendRecordBatch(requests));
      },
      onProgress: (next) => {
        at = next;
        if (reportNow.current.at(-1)?.skipped === false) {
          const rest = remaining(next);
          setReport(rest ? [...skipped, rest] : skipped);
        }
        // runImport checks the signal before sending each subsequent chunk.
        if (replayOnly && next === unconfirmedEnd) controller.abort();
        setRun((current) => (current ? { ...current, next } : current));
      },
    });
    running.current = false;
    // A replaced session's caches are not this run's to touch.
    if (!scope.isCurrent()) {
      if (!left.current) onClose();
      return;
    }
    if (outcome.next > from || (outcome.failure && !batchRefused(outcome.failure.error))) refresh();
    setStart(String(Math.min(outcome.next + 1, total)));
    savedRows.current += outcome.next - from;
    const rest = remaining(outcome.next);
    const notifyAway = (detail?: string) => {
      const summary = [
        savedRows.current > 0 && t("records.imported", { count: savedRows.current }),
        skipped.length > 0 && t("records.importSkippedRanges", { ranges: skipped.map((entry) => `${entry.from + 1}–${entry.to}`).join(", ") }),
        detail,
      ].filter(Boolean).join(" ");
      const message = t(detail ? "records.importAway" : "records.importAwayDone", { name: collection.name, summary });
      toast(message, detail || skipped.length > 0 ? "danger" : "success");
    };
    if (outcome.failure) {
      const failure = outcome.failure;
      // A refused smaller retry cannot settle the original commit, even for its own rows.
      const entry = rest ?? { ...failure, firstSentAt, skipped: false, unconfirmed: !batchRefused(failure.error) };
      setReport([...skipped, entry]);
      if (failure.error === expired) setReplayExpired(true);
      const error = failure.error === expired ? t("records.importExpired") : failureText(t, failure.error);
      if (left.current) notifyAway(`${t(entry.unconfirmed ? "records.importUnknown" : "records.importFailedRows", { from: entry.from + 1, to: entry.to })} ${error}`);
      setRun({ state: "failed", next: outcome.next, error });
      return;
    }
    setReport(rest ? [...skipped, rest] : skipped);
    if (outcome.stopped) {
      if (left.current) notifyAway(rest ? t("records.importUnknown", { from: rest.from + 1, to: rest.to }) : t("records.importStopped", { next: outcome.next + 1 }));
      setRun({ state: "attention", next: outcome.next });
      return;
    }
    if (left.current) {
      notifyAway();
      return;
    }
    if (skipped.length === 0) {
      toast(t("records.imported", { count: savedRows.current }));
      onClose();
      return;
    }
    setRun({ state: "done", next: outcome.next });
  };

  const failedOpen = run?.state === "failed" ? lastReport : undefined;
  const canSkip = failedOpen && !failedOpen.skipped && !pending && (failedOpen.to === total || canBegin(failedOpen.to));

  /** Gives up on the refused chunk (its rows go to the skipped file) and carries on after it. */
  const skipFailed = () => {
    const last = failedOpen;
    if (!last || !canSkip || running.current) return;
    setStart(String(Math.min(last.to + 1, total)));
    setReport(report.map((entry) => (entry === last ? { ...entry, skipped: true } : entry)));
    if (last.to < total) void begin(last.to);
    else setRun({ state: "done", next: total });
  };

  const downloadSkipped = () => {
    const out = RecordExport.forCollection(collection);
    if (!out.append(skippedRows.flatMap((entry) => file.source.slice(entry.from, entry.to)) as RecordData[])) {
      toast(t("records.importSkippedTooLarge", { limit: formatBytes(importFileLimit) }), "danger");
      return;
    }
    downloadBlob(`${collection.name}-skipped.json`, out.blob());
  };

  const reportTitle = t(pending ? "records.importCheck" : "records.importReport");
  const reportHint = pending ? t(mode === "create" ? "records.importCheckCreate" : "records.importCheckUpsert") : t("records.importReportHint");
  const problemTitle = replayOnly ? t("records.importReplayOnly", { from: pending.from + 1, to: pending.to })
    : oversized ? t("records.importLimitProblems") : t("records.importProblems", { count: problemCount });
  const chunks = useMemo(() => plan && limits && startValid && problemCount === 0
    ? countChunks(plan.sizes, first, limits, unconfirmedEnd) : 0, [plan, limits, startValid, problemCount, first, unconfirmedEnd]);
  const skippedFields = [
    file.skipped.system.length > 0 && t("records.importSkipSystem", { fields: file.skipped.system.join(", ") }),
    file.skipped.generated.length > 0 && t("records.importSkipGenerated", { fields: file.skipped.generated.join(", ") }),
    file.skipped.files.length > 0 && t("records.importSkipFiles", { fields: file.skipped.files.join(", ") }),
    file.skipped.passwords.length > 0 && t("records.importSkipPasswords", { fields: file.skipped.passwords.join(", ") }),
  ].filter((line): line is string => Boolean(line));

  return (
    <div className="record-import">
      <p>{t("records.importSummary", { name: loaded.name, count: total, ids: file.withId })}</p>
      <Notice role="note" tone="info">{t("records.importScope")}</Notice>
      {skippedFields.length > 0 && (
        <ul className="record-import-list txt-hint" aria-label={t("records.importSkippedFields")}>
          {skippedFields.map((line) => <li key={line}>{line}</li>)}
        </ul>
      )}
      {problemCount > 0 && (
        <Notice tone="danger" title={problemTitle}>
          <ul className="record-import-list">
            {problems.slice(0, problemsShown).map((problem, index) => <li key={index}>{problemText(t, problem, collection, limits)}</li>)}
          </ul>
          {problemCount > problemsShown && <p>{t("records.importMoreProblems", { count: problemCount - problemsShown })}</p>}
        </Notice>
      )}
      {settings.isError && <Notice tone="danger">{errorText(t, settings.error)}</Notice>}
      {batch && !batch.enabled && <Notice tone="danger">{t("records.importBatchDisabled")}</Notice>}
      {file.problemCount === 0 && (
        <div className="form">
          <Field kind="select" label={t("records.importMode")} value={mode} disabled={run !== null} onChange={(event) => setMode(event.target.value as ImportMode)}
            hint={mode === "create" ? t("records.importModeCreateHint") : t("records.importModeUpsertHint")}
            options={[{ value: "create", label: t("records.importModeCreate") }, { value: "upsert", label: t("records.importModeUpsert") }]} />
          <Field label={t("records.importStart")} type="number" inputMode="numeric" min={1} max={total} mono value={start} disabled={run !== null}
            onChange={(event) => setStart(event.target.value)}
            error={startValid ? undefined : t("records.importStartInvalid", { total })}
            hint={limits && chunks > 0 ? t("records.importChunks", { chunks, max: limits.maxRequests, bytes: formatBytes(limits.maxBodyBytes) }) : undefined} />
          {run?.state !== "done" && (
            <Button size="sm" variant="transparent" disabled={isRunning} loading={settings.isFetching} onClick={() => void settings.refetch()}>
              {t("records.importRefreshLimits")}
            </Button>
          )}
        </div>
      )}
      {run && (
        <JobProgress
          title={t("records.importTask")}
          state={run.state === "done" ? "attention" : run.state}
          detail={
            run.state === "failed" && failedOpen ? t(pending ? "records.importUnknown" : "records.importFailedRows", { from: failedOpen.from + 1, to: failedOpen.to })
              : run.state === "attention" ? t("records.importStopped", { next: run.next + 1 })
                : run.state === "done" ? t("records.importDoneSkipped", { count: skippedCount })
                  : t("records.importProgress", { done: run.next, total })
          }
          done={run.next}
          total={total}
          error={run.state === "failed" ? run.error : undefined}
        />
      )}
      {report.length > 0 && (
        <section aria-label={reportTitle}>
          <h3 className="record-import-heading">{reportTitle}</h3>
          {pending && !failedOpen && <p>{t("records.importUnknown", { from: pending.from + 1, to: pending.to })}</p>}
          {!replayExpired && <p className="txt-hint">{reportHint}</p>}
          <ul className="record-import-list">
            {report.map((entry, index) => (
              <li key={index}>
                {t(entry.skipped ? "records.importReportSkipped" : "records.importReportFailed", { from: entry.from + 1, to: entry.to })} {failureText(t, entry.error)}
              </li>
            ))}
          </ul>
        </section>
      )}
      <div className="modal-actions">
        {skippedRows.length > 0 && !isRunning && <Button variant="transparent" onClick={downloadSkipped}>{t("records.importDownloadSkipped", { count: skippedCount })}</Button>}
        {isRunning ? (
          <Button variant="secondary" onClick={() => abort.current?.abort()}>{t("records.stop")}</Button>
        ) : (
          <Button variant="secondary" onClick={onClose}>{t(run ? "common.close" : "common.cancel")}</Button>
        )}
        {failedOpen && !pending && <Button variant="secondary" disabled={!canSkip} onClick={skipFailed}>{t("records.importSkip", { from: failedOpen.from + 1, to: failedOpen.to })}</Button>}
        {run?.state !== "done" && (
          <Button disabled={!ready} loading={isRunning} onClick={() => void begin(startRow - 1)}>
            {replayOnly ? t("records.importRetryRange", { from: pending.from + 1, to: pending.to })
              : startRow > 1 && startValid ? t("records.importResume", { row: startRow }) : t("records.importStartButton", { count: total })}
          </Button>
        )}
      </div>
    </div>
  );
}
