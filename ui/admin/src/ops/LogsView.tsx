import { Badge } from "@yakihyuk0728/stratum-ui";
import { useEffect, useId, useState, type ComponentProps } from "react";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { DateTimeInput, parseDateTime } from "../components/DateTimeInput";
import { Searchbar, Select } from "../components/Field";
import { RiDeleteBinLine, RiFileList3Line, RiRouteLine, RiSearchLine } from "@remixicon/react";
import { clearRequestLogs, deleteRequestLogsBefore } from "../api/logs";
import { errorText, windowOpen, windowShifted } from "../app/queries";
import { Button, RefreshButton } from "../components/Button";
import { ConfirmDialog } from "../components/Dialog";
import { EmptyState, LoadMore, WindowNotice } from "../components/Feedback";
import { QueryView, useHeld } from "../components/QueryView";
import { Row, Table, TableScroll } from "../components/Table";
import { SplitView } from "../components/SplitView";
import { toast } from "../components/Toast";
import { useT } from "../i18n";
import { statusTone } from "./format";
import { LogDetail } from "./LogDetail";
import { LogStats } from "./LogStats";
import { logFilterFrom, logsKey, logsQuery, logStatsQuery } from "./queries";
import { useTimeFormat } from "../app/format";
import { useSearchState } from "../app/search";
import "../styles/ops.css";

const methods = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"];
const filterKeys = ["status", "method", "route", "q", "from", "to"];

/** Header actions: refresh, and delete — everything, or only what is older than the "To" filter when one is set. */
export function LogsActions() {
  const t = useT();
  const time = useTimeFormat();
  const { params, update } = useSearchState();
  const queryClient = useQueryClient();
  const [confirm, setConfirm] = useState(false);
  const before = logFilterFrom(params).to;
  const stats = useQuery({ ...logStatsQuery({ to: before }), enabled: confirm });
  const clear = useMutation({
    mutationFn: async () => (before ? (await deleteRequestLogsBefore(before)).deleted : clearRequestLogs()),
    onSuccess: (deleted) => {
      // A full delete restarts ids at 1, so nothing cached may survive.
      update({ entry: null });
      void queryClient.resetQueries({ queryKey: logsKey });
      toast(deleted === undefined ? t("ops.logs.cleared") : t("ops.logs.deletedBefore", { count: String(deleted) }));
    },
    onError: (error) => toast(errorText(t, error), "danger"),
    onSettled: () => setConfirm(false),
  });
  return (
    <>
      {/* Back to the newest page; refetching every loaded page would cost one request each. */}
      <RefreshButton queryKey={logsKey} reset />
      <Button size="sm" variant="secondary" icon={RiDeleteBinLine} onClick={() => setConfirm(true)}>{before ? t("ops.logs.deleteBefore") : t("ops.logs.clear")}</Button>
      <ConfirmDialog
        open={confirm}
        title={before ? t("ops.logs.deleteBeforeTitle", { time: time(before) }) : t("ops.logs.clearTitle")}
        message={
          before
            ? t("ops.logs.deleteBeforeText", { count: stats.data ? String(stats.data.total) : "?" })
            : stats.data ? t("ops.logs.clearTextCount", { count: String(stats.data.total) }) : t("ops.logs.clearText")
        }
        confirmLabel={before ? t("ops.logs.deleteBefore") : t("ops.logs.clearConfirm")}
        danger
        typed={{ phrase: t("nav.logs"), label: t("common.typeToConfirm", { name: t("nav.logs") }) }}
        busy={clear.isPending}
        onConfirm={() => clear.mutate()}
        onCancel={() => setConfirm(false)}
      />
    </>
  );
}

/** Request logs: status-class bars, filters, the newest-first list with "load more", and the entry pane. */
export function LogsView() {
  const t = useT();
  const time = useTimeFormat();
  const { params, update } = useSearchState();
  const filter = logFilterFrom(params);
  // The validated class, so a malformed ?status= reads as "all" everywhere.
  const status = filter.statusClass ? String(filter.statusClass) : "";
  const logs = useHeld(useInfiniteQuery(logsQuery(filter)));
  const queryClient = useQueryClient();
  const items = logs.data?.pages.flatMap((page) => page.items) ?? [];
  const shifted = windowShifted(logs.data);
  const entry = params.get("entry");
  const filtered = filterKeys.some((key) => params.has(key));
  const set = (key: string) => (value: string) => update({ [key]: value || null });

  const list = (
    <>
      <LogStats range={{ from: filter.from, to: filter.to }} active={status} onPick={set("status")} />
      <div className="toolbar ops-filters">
        <Select size="sm" className="control-fit" aria-label={t("ops.logs.status")} value={status} onChange={(event) => set("status")(event.target.value)}>
          <option value="">{t("ops.logs.anyStatus")}</option>
          {[1, 2, 3, 4, 5].map((c) => (
            <option key={c} value={c}>{c}xx</option>
          ))}
        </Select>
        <Select size="sm" className="control-fit" aria-label={t("ops.logs.method")} value={params.get("method") ?? ""} onChange={(event) => set("method")(event.target.value)}>
          <option value="">{t("ops.logs.anyMethod")}</option>
          {methods.map((method) => (
            <option key={method} value={method}>{method}</option>
          ))}
        </Select>
        <SearchParam param="q" label={t("ops.logs.search")} icon={RiSearchLine} primary maxLength={256} placeholder={t("ops.logs.searchPlaceholder")} />
        <SearchParam param="route" label={t("ops.logs.route")} icon={RiRouteLine} mono placeholder={t("ops.logs.routePlaceholder")} />
        <div className="ops-range-pair">
          <RangeParam param="from" label={t("ops.logs.from")} />
          <RangeParam param="to" label={t("ops.logs.to")} />
        </div>
        {filtered && <Button size="sm" variant="transparent" onClick={() => update(Object.fromEntries(filterKeys.map((key) => [key, null])))}>{t("ops.clearFilters")}</Button>}
        {/* Always there, so the count arriving never rewraps the toolbar. */}
        <span className="toolbar-count">{logs.data && (logs.hasNextPage || shifted ? t("ops.logs.window", { count: items.length }) : t("ops.logs.count", { count: items.length }))}</span>
      </div>
      <TableScroll>
        <QueryView query={logs} isEmpty={(data) => data.pages.every((page) => page.items.length === 0)}
          empty={<EmptyState icon={RiFileList3Line}>{filtered ? t("ops.logs.noMatch") : t("ops.logs.empty")}</EmptyState>}>
          {() => (
            <>
              {shifted && (
                <WindowNotice action={t("ops.logs.newest")} onReset={(button) => {
                  button.closest(".grid-scroll")?.scrollTo(0, 0);
                  void queryClient.resetQueries({ queryKey: logsQuery(filter).queryKey });
                }}>{t("ops.logs.shifted", { count: items.length })}</WindowNotice>
              )}
              <Table className="ops-grid" label={t("nav.logs")}>
                <thead>
                  <tr>
                    <th>{t("ops.logs.time")}</th>
                    <th>{t("ops.logs.status")}</th>
                    <th>{t("ops.logs.request")}</th>
                    <th className="num ops-minor">{t("ops.logs.duration")}</th>
                    <th className="ops-minor">{t("ops.logs.attributes")}</th>
                  </tr>
                </thead>
                <tbody>
                  {items.map((item) => {
                    const id = String(item.id);
                    return (
                      <Row key={id} current={entry === id} onOpen={() => update({ entry: id })}>
                        <td className="mono cell-time">{time(item.at)}</td>
                        <td><Badge className="mono" tone={statusTone(item.status)}>{item.status}</Badge></td>
                        <td className="ops-request" title={`${item.method} ${item.route}`}>
                          <span className="ops-method">{item.method}</span>
                          <span className="mono">{item.route}</span>
                        </td>
                        <td className="num ops-minor">{String(item.durationMs)} ms</td>
                        <td className="ops-minor">
                          {item.clientIP && <Badge className="mono">{item.clientIP}</Badge>}
                          {item.authKind && <Badge>{item.authKind}</Badge>}
                        </td>
                      </Row>
                    );
                  })}
                </tbody>
              </Table>
              {/* Once the window is full a page in keeps the height the same, so the footer could stay in view and
                  load the whole history; from then on each page takes a click. */}
              <LoadMore query={logs} auto={windowOpen(logs.data)} />
            </>
          )}
        </QueryView>
      </TableScroll>
    </>
  );

  return (
    <SplitView
      list={list}
      paneLabel={t("ops.logs.detail")}
      onClose={() => update({ entry: null })}
      pane={entry ? <LogDetail key={entry} id={entry} onClose={() => update({ entry: null })} onFilterRoute={(method, route) => update({ method, route })} /> : null}
    />
  );
}

/** One end of the time range: a local wall time in the URL, applied once the typed text is a whole date (or empty). */
function RangeParam({ param, label }: { param: "from" | "to"; label: string }) {
  const { params, update } = useSearchState();
  const id = useId();
  return (
    <div className="ops-range">
      <label htmlFor={id}>{label}</label>
      <DateTimeInput id={id} size="sm" className="control-fit" value={params.get(param) ?? ""} onChange={(value) => {
        if (value === "" || parseDateTime(value)) update({ [param]: value || null }, { replace: true });
      }} />
    </div>
  );
}

/** A search box bound to one URL parameter: Enter applies it, clearing the box drops it (replacing the history entry). */
function SearchParam({ param, ...rest }: { param: string } & Omit<ComponentProps<typeof Searchbar>, "value" | "onChange" | "name">) {
  const { params, update } = useSearchState();
  const applied = params.get(param) ?? "";
  const [text, setText] = useState(applied);
  useEffect(() => setText(applied), [applied]);
  return (
    <form role="search" onSubmit={(event) => {
      event.preventDefault();
      update({ [param]: text.trim() || null });
    }}>
      <Searchbar size="sm" {...rest} name={param} value={text} onChange={(event) => {
        setText(event.target.value);
        if (!event.target.value) update({ [param]: null }, { replace: true });
      }} />
    </form>
  );
}
