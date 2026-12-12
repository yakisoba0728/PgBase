import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RiUploadLine } from "@remixicon/react";
import type { Collection } from "../api/collections";
import { ApiError, captureSessionScope } from "../api/http";
import { sendRecordBatch, type RecordData } from "../api/records";
import { downloadBlob } from "../app/download";
import { formatBytes } from "../app/format";
import { errorText } from "../app/queries";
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
  countChunks,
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
      const file = readImportFile(await picked.text(), collection);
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
  /** The first row not yet saved. */
  next: number;
  error?: string;
}

/** A row in the report: a refused chunk, and whether the operator chose to skip it. */
interface Report extends ImportFailure {
  skipped: boolean;
}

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
  // A run started right after a skip must see that skip, not the report of the render that started it.
  const reportNow = useRef<Report[]>([]);
  const setReport = (next: Report[]) => {
    reportNow.current = next;
    setReportState(next);
  };
  // Rows saved by every run of this dialog, for the closing toast.
  const savedRows = useRef(0);
  const abort = useRef<AbortController | null>(null);
  const left = useRef(false);
  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
      abort.current?.abort();
    };
  }, []);

  const batch = settings.data?.batch;
  // A JSON batch is capped below batch.maxBodyBytes (which sizes multipart bodies), so chunks use the smaller cap.
  const limits = batch ? importLimits(batch) : undefined;
  const plan = useMemo(() => (file.problemCount === 0 ? planImport(file, collection.name, mode, loaded.key) : null), [file, collection.name, mode, loaded.key]);
  const extra = plan && limits ? planProblems(file, plan, mode, limits) : { problems: [], count: 0 };
  const problems = [...file.problems, ...extra.problems];
  const problemCount = file.problemCount + extra.count;
  const startRow = Number(start);
  const startValid = Number.isInteger(startRow) && startRow >= 1 && startRow <= total;
  const isRunning = run?.state === "running";
  running.current = isRunning;
  const ready = plan !== null && limits !== undefined && batch?.enabled === true && problemCount === 0 && startValid && !isRunning;
  const skippedRows = report.filter((entry) => entry.skipped);
  const skippedCount = skippedRows.reduce((sum, entry) => sum + entry.to - entry.from, 0);

  /** Lists start over (the import's rows can land anywhere in their order); open records and their files reload. */
  const refresh = () => {
    void queryClient.resetQueries({ queryKey: ["records", collection.name, "list"] });
    void queryClient.invalidateQueries({ queryKey: ["records", collection.name], predicate: (query) => query.queryKey[2] !== "list" });
  };

  const begin = async (from: number) => {
    if (!plan || !limits || isRunning) return;
    const scope = captureSessionScope();
    const controller = new AbortController();
    abort.current = controller;
    running.current = true;
    setRun({ state: "running", next: from });
    const outcome = await runImport(plan, from, {
      limits,
      signal: controller.signal,
      send: (requests) => scope.run(() => sendRecordBatch(requests)),
      onProgress: (next) => setRun((current) => (current ? { ...current, next } : current)),
    });
    running.current = false;
    // A replaced session's caches are not this run's to touch.
    if (!scope.isCurrent()) {
      if (!left.current) onClose();
      return;
    }
    if (outcome.next > from) refresh();
    setStart(String(Math.min(outcome.next + 1, total)));
    savedRows.current += outcome.next - from;
    if (outcome.failure) {
      const failure = outcome.failure;
      // A retried chunk refused again replaces its earlier entry instead of repeating it.
      const last = reportNow.current.at(-1);
      const earlier = last && !last.skipped && last.from === failure.from && last.to === failure.to ? reportNow.current.slice(0, -1) : reportNow.current;
      setReport([...earlier, { ...failure, skipped: false }]);
      const error = failureText(t, failure.error);
      if (left.current) toast(`${t("records.importFailedRows", { from: failure.from + 1, to: failure.to })} ${error}`, "danger");
      setRun({ state: "failed", next: outcome.next, error });
      return;
    }
    if (outcome.stopped) {
      if (left.current) toast(t("records.importStopped", { next: outcome.next + 1 }), "danger");
      setRun({ state: "attention", next: outcome.next });
      return;
    }
    if (!reportNow.current.some((entry) => entry.skipped)) {
      toast(t("records.imported", { count: savedRows.current }));
      if (!left.current) onClose();
      return;
    }
    setRun({ state: "done", next: outcome.next });
  };

  /** Gives up on the refused chunk (its rows go to the skipped file) and carries on after it. */
  const skipFailed = () => {
    const last = report.at(-1);
    if (!last || last.skipped || run?.state !== "failed") return;
    setReport(report.map((entry) => (entry === last ? { ...entry, skipped: true } : entry)));
    if (last.to < total) void begin(last.to);
    else setRun({ state: "done", next: total });
  };

  const downloadSkipped = () => {
    const out = new RecordExport();
    out.append(skippedRows.flatMap((entry) => file.source.slice(entry.from, entry.to)) as RecordData[]);
    downloadBlob(`${collection.name}-skipped.json`, out.blob());
  };

  const failedOpen = run?.state === "failed" ? report.at(-1) : undefined;
  const chunks = plan && limits && startValid ? countChunks(plan.sizes, startRow - 1, limits) : 0;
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
        <Notice tone="danger" title={t("records.importProblems", { count: problemCount })}>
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
          <Field kind="select" label={t("records.importMode")} value={mode} disabled={isRunning} onChange={(event) => setMode(event.target.value as ImportMode)}
            hint={mode === "create" ? t("records.importModeCreateHint") : t("records.importModeUpsertHint")}
            options={[{ value: "create", label: t("records.importModeCreate") }, { value: "upsert", label: t("records.importModeUpsert") }]} />
          <Field label={t("records.importStart")} type="number" inputMode="numeric" min={1} max={total} mono value={start} disabled={isRunning}
            onChange={(event) => setStart(event.target.value)}
            error={startValid ? undefined : t("records.importStartInvalid", { total })}
            hint={limits && startValid ? t("records.importChunks", { chunks, max: limits.maxRequests, bytes: formatBytes(limits.maxBodyBytes) }) : undefined} />
        </div>
      )}
      {run && (
        <JobProgress
          title={t("records.importTask")}
          state={run.state === "done" ? "attention" : run.state}
          detail={
            run.state === "failed" && failedOpen ? t("records.importFailedRows", { from: failedOpen.from + 1, to: failedOpen.to })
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
        <section aria-label={t("records.importReport")}>
          <h3 className="record-import-heading">{t("records.importReport")}</h3>
          <p className="txt-hint">{t("records.importReportHint")}</p>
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
        {failedOpen && !isRunning && <Button variant="secondary" onClick={skipFailed}>{t("records.importSkip", { from: failedOpen.from + 1, to: failedOpen.to })}</Button>}
        {run?.state !== "done" && (
          <Button disabled={!ready} loading={isRunning} onClick={() => void begin(startRow - 1)}>
            {startRow > 1 && startValid ? t("records.importResume", { row: startRow }) : t("records.importStartButton", { count: total })}
          </Button>
        )}
      </div>
    </div>
  );
}
