import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { RiFileUploadLine } from "@remixicon/react";
import { ApiError, parseJson } from "../api/http";
import type { CollectionCatalog } from "../api/collections";
import { previewSchemaImport, type SchemaDocument } from "../api/schema";
import { errorText } from "../app/queries";
import { catalogChanged, collectionsQuery } from "../collections/queries";
import { decodeImportFile } from "../collections/recordImport";
import { trackOperation, untrackOperation, watchOperation } from "../app/operations";
import { Button, FileButton } from "../components/Button";
import { UnsavedGuard } from "../components/UnsavedGuard";
import { ChangeList } from "../components/ChangeList";
import { CodeArea } from "../components/CodeArea";
import { ConfirmDialog } from "../components/Dialog";
import { EmptyState, ErrorState, Skeleton, Notice } from "../components/Feedback";
import { Checkbox } from "../components/Field";
import { toast } from "../components/Toast";
import { hasMessage, useT, type Translate } from "../i18n";
import { newIdentity, Undecided } from "../schema/apply";
import { dangerousStatement } from "../schema/draft";
import { importSections, mayHaveRun, problemList, readPending, writePending, type PendingImport } from "./model";
import { runImport } from "./queries";
import { PaneHeader } from "../components/SplitView";
import "../styles/devtools.css";

class InvalidJson extends Error {}

// A refused resend does not settle the original import.
const uncertainImport = (error: unknown) => mayHaveRun(error) || (error instanceof ApiError && (error.status === 429 || error.code === "idempotency_in_progress"));

const codeText = (t: Translate, code: string) => {
  const key = `schema.error.${code}`;
  return hasMessage(key) ? t(key) : code;
};

/** Paste or load a document, preview the server's plan, then apply exactly that preview. */
export function SchemaImport() {
  const t = useT();
  const queryClient = useQueryClient();
  const catalog = useQuery({ ...collectionsQuery, select: (data: CollectionCatalog) => data });
  const [text, setText] = useState("");
  const [appliedText, setAppliedText] = useState("");
  const reading = useRef(0);
  const [readingFile, setReadingFile] = useState(false);
  const [deleteOverride, setDeleteOverride] = useState<boolean>();
  const changeText = (value: string) => {
    reading.current++;
    setReadingFile(false);
    setText(value.replace(/^\uFEFF/, ""));
    setDeleteOverride(undefined);
  };
  const document = useMemo(() => {
    if (!text) return null;
    try {
      return parseJson(text) as SchemaDocument | null;
    } catch {
      return null;
    }
  }, [text]);
  // The document supplies the default. A checkbox override belongs only to this input.
  const deleteMissing = deleteOverride ?? (document?.deleteMissing === true);
  const [pending, setPending] = useState<PendingImport | null>(readPending);
  const [confirming, setConfirming] = useState(false);

  const preview = useMutation({
    mutationFn: (input: { text: string; deleteMissing: boolean; document: SchemaDocument | null }) => {
      if (!input.document) throw new InvalidJson();
      return previewSchemaImport(input.document);
    },
  });

  const apply = useMutation({
    mutationFn: async (next: PendingImport) => {
      const resuming = pending?.identity.operationId === next.identity.operationId;
      writePending(next);
      setPending(next);
      trackOperation({ kind: "import", id: next.identity.operationId, checksum: next.checksum });
      const release = watchOperation(next.identity.operationId);
      try {
        return await runImport(next, resuming);
      } catch (error) {
        if (resuming && !(error instanceof ApiError && error.code === "schema_operation_failed")) throw new Undecided(next.identity.operationId);
        if (!uncertainImport(error)) untrackOperation(next.identity.operationId);
        throw error;
      } finally {
        release();
      }
    },
    onSuccess: (result, next) => {
      untrackOperation(next.identity.operationId);
      writePending(null);
      setPending(null);
      setAppliedText(text);
      preview.reset();
      void catalogChanged(queryClient);
      void queryClient.invalidateQueries({ queryKey: ["schema-export"] });
      toast(result.version === undefined ? t("devtools.import.applied") : t("devtools.import.appliedVersion", { version: result.version }));
    },
    onError: (error) => {
      // Only a definite answer ends the operation; a lost or undecided one stays resumable.
      if (uncertainImport(error)) return;
      writePending(null);
      setPending(null);
      // A resumed apply after reload has no plan on screen to carry the error.
      toast(`${t("devtools.import.failed")} ${errorText(t, error)}`, "danger");
    },
  });

  // After a reload, ask again about an apply whose answer this tab never saw.
  useEffect(() => {
    const stored = readPending();
    if (stored) apply.mutate(stored);
    return () => { reading.current++; };
  }, []); // mount only

  const loadFile = async ([file]: File[]) => {
    if (!file) return;
    const generation = ++reading.current;
    setReadingFile(true);
    try {
      const bytes = new Uint8Array(await file.arrayBuffer());
      if (generation === reading.current) changeText(decodeImportFile(bytes));
    } catch {
      if (generation !== reading.current) return;
      setReadingFile(false);
      toast(t("devtools.import.readFailed"), "danger");
    }
  };

  const applying = apply.isPending || pending !== null;
  const canPreview = !applying && !readingFile && !preview.isPending && text.trim() !== "";
  const runPreview = () => {
    if (!canPreview) return;
    setConfirming(false);
    if (apply.isError) apply.reset();
    preview.mutate({
      text, deleteMissing,
      document: document && deleteOverride !== undefined ? { ...document, deleteMissing } : document,
    });
  };

  const plan = preview.data;
  const stale = preview.variables !== undefined && (preview.variables.text !== text || preview.variables.deleteMissing !== deleteMissing);
  // Another tab can advance the schema or restore an older version.
  const catalogBehind = !!plan?.changes.length && !!catalog.data && catalog.data.version < plan.baseVersion;
  const planBehind = !!plan && !!catalog.data && catalog.data.version > plan.baseVersion;
  const catalogMismatch = catalogBehind || planBehind;
  const waitingForCatalog = !!plan?.changes.length && (!catalog.data || catalogBehind);
  const { refetch } = catalog;
  useEffect(() => {
    if (catalogMismatch) void refetch({ cancelRefetch: false });
  }, [catalogMismatch, refetch]);
  const sections = useMemo(() => {
    if (!plan?.changes.length || !catalog.data || waitingForCatalog || planBehind) return [];
    return importSections(plan, Object.values(catalog.data.collections));
  }, [plan, catalog.data, waitingForCatalog, planBehind]);
  const losing = sections.filter((section) => section.danger);
  const danger = losing.length > 0;
  const lost = apply.error !== null && uncertainImport(apply.error);
  const canApply = !!plan && !stale && !planBehind && !waitingForCatalog && !applying && !readingFile;
  const start = () => canApply && apply.mutate({ identity: newIdentity(), document: plan.document, baseVersion: plan.baseVersion, checksum: plan.checksum });

  let body;
  if (pending && (apply.isPending || lost)) {
    body = (
      <Notice role="status" title={apply.isPending ? t("devtools.import.applying") : t(apply.error instanceof Undecided ? "schema.undecidedTitle" : "schema.lostTitle")}>
        <p className="mono dt-muted">{pending.identity.operationId}</p>
        {!apply.isPending && (
          <>
            <p>{t("schema.lostText")}</p>
            <Button size="sm" variant="secondary" onClick={() => apply.mutate(pending)}>{t("schema.checkAgain")}</Button>
          </>
        )}
      </Notice>
    );
  } else if (preview.isPending) {
    body = <Skeleton variant="form" />;
  } else if (preview.error && !stale) {
    const problems = preview.error instanceof ApiError ? problemList(preview.error.details) : [];
    body = (
      <Notice tone="danger" title={t("devtools.import.rejected")}>
        <p>{preview.error instanceof InvalidJson ? t("schema.error.invalid_json") : errorText(t, preview.error)}</p>
        {problems.length > 0 && (
          <ul className="dt-problems">
            {problems.map((problem) => (
              <li key={problem.path}>
                <span className="mono">{problem.path}</span>
                <span>{problem.codes.map((code) => codeText(t, code)).join(", ")}</span>
              </li>
            ))}
          </ul>
        )}
      </Notice>
    );
  } else if (!plan) {
    body = <EmptyState icon={RiFileUploadLine}>{t("devtools.import.empty")}</EmptyState>;
  } else if (planBehind) {
    body = <Notice role="status">{t("error.schema_conflict")}</Notice>;
  } else if (waitingForCatalog) {
    body = catalog.isPending || catalog.isFetching ? <Skeleton variant="form" /> : (
      <ErrorState query={catalog}>{catalog.isError ? undefined : t("error.schema_conflict")}</ErrorState>
    );
  } else {
    body = (
      <>
        {apply.error && (
          <Notice tone="danger" title={t("devtools.import.failed")}>{errorText(t, apply.error)}</Notice>
        )}
        {stale && <Notice role="status">{t("devtools.import.stale")}</Notice>}
        {danger && (
          <Notice tone="danger" title={t("schema.dangerTitle")}>{t("schema.dangerText")}</Notice>
        )}
        {sections.length === 0 && <p className="dt-muted">{t("devtools.import.metadataOnly")}</p>}
        {sections.map((section) => (
          <ChangeList key={section.name} title={section.name} changes={section.items} sql={section.sql} dangerous={dangerousStatement} emptyText={t("devtools.import.metadataOnly")} />
        ))}
      </>
    );
  }

  return (
    <div className="dt-transfer">
      <section className="dt-main dt-import-input" aria-label={t("devtools.import.document")}>
        <div className="toolbar toolbar-inset">
          <FileButton size="sm" icon={RiFileUploadLine} accept="application/json,.json" disabled={applying} onFiles={loadFile}>{t("devtools.import.load")}</FileButton>
          <Checkbox disabled={applying || readingFile} label={t("devtools.import.deleteMissing")} checked={deleteMissing} onChange={(event) => setDeleteOverride(event.target.checked)} />
          <div className="actions">
            <Button size="sm" variant="secondary" disabled={!canPreview} loading={preview.isPending || readingFile} onClick={runPreview}>{t("devtools.import.preview")}</Button>
          </div>
        </div>
        <CodeArea disabled={applying} fill label={t("devtools.import.document")} placeholder={t("devtools.import.placeholder")} value={text} onChange={(event) => changeText(event.target.value)} onSubmit={runPreview} />
      </section>
      <section className="dt-plan" aria-label={t("devtools.import.plan")}>
        <PaneHeader title={t("devtools.import.plan")} />
        <div className="pane-body">{body}</div>
        <footer className="pane-footer">
          <Button
            variant={danger ? "danger" : "primary"}
            loading={apply.isPending}
            disabled={!canApply}
            onClick={() => (danger ? setConfirming(true) : start())}
          >
            {t("schema.apply")}
          </Button>
        </footer>
      </section>
      <UnsavedGuard dirty={(text.trim() !== "" && text !== appliedText) || pending !== null} busy={apply.isPending} />
      {/* Data loss is confirmed by typing the first affected collection's name (all are listed); a resumed apply after reload was confirmed before. */}
      <ConfirmDialog open={confirming && danger && canApply} danger title={t("devtools.import.confirmTitle")} message={t("devtools.import.confirmText")} confirmLabel={t("schema.apply")}
        typed={{ phrase: losing[0]?.name ?? "", label: t("common.typeToConfirm", { name: losing[0]?.name ?? "" }) }} onConfirm={() => { setConfirming(false); start(); }} onCancel={() => setConfirming(false)}>
        <ul className="dt-problems">
          {losing.map((section) => (
            <li key={section.name}>
              <span className="mono">{section.name}</span>
              <span>{section.items.filter((item) => item.danger).map((item) => item.name).join(", ")}</span>
            </li>
          ))}
        </ul>
      </ConfirmDialog>
    </div>
  );
}
