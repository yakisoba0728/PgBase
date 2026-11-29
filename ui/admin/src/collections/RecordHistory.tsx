import { useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import type { RecordHistoryEntry } from "../api/records";
import { useTimeFormat } from "../app/format";
import { ErrorState, LoadMore, Skeleton } from "../components/Feedback";
import { useT, type Translate } from "../i18n";
import { recordHistoryQuery } from "./queries";

const operationKey = {
  create: "records.historyCreate",
  update: "records.historyUpdate",
  delete: "records.historyDelete",
} as const;

function actorText(t: Translate, actor: RecordHistoryEntry["actor"]): string {
  const kind = t(`records.historyActor.${actor.kind}`);
  if (actor.kind === "anonymous") return kind;
  return `${kind} · ${actor.name ?? actor.id}`;
}

/**
 * Who changed this record and when, read from the append-only audit trail.
 * The section loads only once it is opened, so a closed one costs nothing.
 */
export function RecordHistory({ collection, recordId }: { collection: string; recordId: string }) {
  const t = useT();
  const [open, setOpen] = useState(false);
  return (
    <details className="schema-sql record-history" onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary>{t("records.history")}</summary>
      {open && <HistoryList collection={collection} recordId={recordId} />}
    </details>
  );
}

function HistoryList({ collection, recordId }: { collection: string; recordId: string }) {
  const t = useT();
  const time = useTimeFormat();
  const query = useInfiniteQuery(recordHistoryQuery(collection, recordId));
  if (query.isError && !query.data) return <ErrorState query={query} />;
  if (!query.data) return <Skeleton variant="form" />;
  const items = query.data.pages.flatMap((page) => page.items);
  if (items.length === 0) return <p className="field-hint">{t("records.historyEmpty")}</p>;
  return (
    <>
      <ol className="record-history-list" aria-label={t("records.history")}>
        {items.map((entry) => (
          <li key={entry.eventId} className="record-history-entry">
            <div className="record-history-head">
              <strong>{t(operationKey[entry.operation])}</strong>
              <span className="mono">{t("records.historyVersion", { version: entry.version })}</span>
              <time className="mono" dateTime={entry.committedAt}>{time(entry.committedAt, true)}</time>
            </div>
            <div className="field-hint">{actorText(t, entry.actor)}</div>
            {entry.changedFields.length > 0 && <div className="field-hint">{t("records.historyFields", { fields: entry.changedFields.join(", ") })}</div>}
            <div className="field-hint mono" title={entry.requestId}>{t("records.historyRequest", { id: entry.requestId })}</div>
          </li>
        ))}
      </ol>
      <LoadMore query={query} />
    </>
  );
}
