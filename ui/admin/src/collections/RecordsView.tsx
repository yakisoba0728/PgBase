import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Searchbar } from "../components/Field";
import {
  RiAddLine,
  RiArrowUpDoubleLine,
  RiDeleteBinLine,
  RiDownload2Line,
  RiFilterLine,
  RiInboxLine,
  RiQuestionLine,
} from "@remixicon/react";
import type { Collection } from "../api/collections";
import { ApiError } from "../api/http";
import { type RecordPage } from "../api/records";
import { windowOpen, windowShifted } from "../app/queries";
import { Button, IconButton, RefreshButton } from "../components/Button";
import { ConfirmDialog } from "../components/Dialog";
import { Dropdown, DropdownItem, Popover } from "../components/Popover";
import { EmptyState, LoadMore, WindowNotice } from "../components/Feedback";
import { QueryView, useHeld } from "../components/QueryView";
import { TableScroll } from "../components/Table";
import { SplitView } from "../components/SplitView";
import { ValuePeek, type Peek } from "../components/ValuePeek";
import { hasMessage, useT, type Translate } from "../i18n";
import { selectionAfterDelete, uniqueRecords } from "./bulk";
import { ColumnSettings } from "./ColumnSettings";
import { useColumnPrefs } from "./columns";
import { collectionsQuery, countText, recordListKey, recordsListQuery } from "./queries";
import { RecordEditor } from "./RecordEditor";
import { RecordImportDialog } from "./RecordImportDialog";
import { RecordsTable } from "./RecordsTable";
import { useRecordTasks } from "./useRecordTasks";
import { buildFilter, useRecordsUrl } from "./useRecordsUrl";
import "../styles/records.css";

/** Header actions of the Records tab. */
export function RecordsActions({ collection }: { collection: Collection }) {
  const t = useT();
  const url = useRecordsUrl();
  return (
    <>
      {/* Reset, not invalidate: refetching every loaded page of a long list would cost hundreds of requests. */}
      <RefreshButton queryKey={recordListKey(collection.name)} reset />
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
  // "All matching" is pinned to the filter it was chosen under, so a filter change can never widen it.
  const scopeFilter = buildFilter(url.filter, collection.fields);
  const [matchScope, setMatchScope] = useState<string | null>(null);
  const { running, exporting, taskView, runDelete, runExport, exportRows } = useRecordTasks({
    collection,
    record: url.record,
    close: url.close,
    held: Boolean(records.isHeld),
    projected: Boolean(list.queryKey[3].fields),
    onDeleted: (ids, filtered, outcome) => {
      setSelected((previous) => selectionAfterDelete(previous, ids, filtered, outcome));
      setMatchScope(null);
    },
  });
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
      <Dropdown disabled={running || records.isHeld} label={exporting ? t("records.exporting") : t("records.export")} icon={RiDownload2Line} heading={t("records.exportJson")}>
        {/* With every matching record selected, "All matching records" below is the selection. */}
        {count > 0 && !matchingAll && <DropdownItem onSelect={() => exportRows(chosen, "selected")}>{t("records.exportSelected", { count })}</DropdownItem>}
        <DropdownItem onSelect={() => exportRows(items, "loaded")}>{t("records.exportLoaded", { count: items.length })}</DropdownItem>
        <DropdownItem onSelect={() => !running && !records.isHeld && void runExport({ kind: "all", filter: scopeFilter, sort: url.sort })}>{t("records.exportAll")}</DropdownItem>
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
