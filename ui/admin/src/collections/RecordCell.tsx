import { Badge } from "@yakihyuk0728/stratum-ui";
import { memo, type MouseEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { RiExpandDiagonal2Line } from "@remixicon/react";
import { stringify } from "lossless-json";
import type { Collection, CollectionField } from "../api/collections";
import type { RecordData } from "../api/records";
import { useT } from "../i18n";
import { FileThumb } from "./FileThumb";
import { cellView, fieldKind, shortDate } from "./fields";
import { recordFilesQuery } from "./queries";
import { labelField, recordLabel } from "./relation";
import { IconButton } from "../components/Button";

/** Fixed column widths: the grid uses table-layout: fixed so rows can be windowed without reflow. */
export function columnWidth(field: CollectionField | undefined): number {
  if (!field) return 192;
  switch (fieldKind(field)) {
    case "bool":
      return 104;
    case "number":
      return field.type === "integer" ? 120 : 164;
    case "date":
    case "autodate":
      return 192;
    case "geo":
    case "select":
    case "file":
      return 164;
    case "editor":
    case "json":
      return 280;
    case "relations":
    case "multiselect":
      return 260;
    default:
      return 240;
  }
}

// Past this many characters a cell offers the full value in a panel.
const longText = 36;

export type OnPeek = (label: string, text: string, anchor: HTMLElement) => void;

interface CellProps {
  field: CollectionField | undefined;
  /** Name of a system column when `field` is absent. */
  name: string;
  record: RecordData;
  /** A legacy field called expand contains user data, even when it looks like relation labels. */
  storedExpand?: boolean;
  collection: string;
  catalog: Collection[];
  /** False while scrolling or outside the viewport: per-row requests (file lists, thumbnails) wait. */
  settled: boolean;
  onPeek: OnPeek;
}

/** One grid cell; memoised because a scroll re-renders every visible row. */
export const RecordCell = memo(function RecordCell({ field, name, record, storedExpand, collection, catalog, settled, onPeek }: CellProps) {
  const t = useT();
  const value = record[name];
  if (!field) {
    return <td title={typeof value === "string" ? value : undefined}>{typeof value === "string" ? shortDate(value) : <span className="na">{t("common.na")}</span>}</td>;
  }
  const view = cellView(field, value);
  const peek = (full: () => string) => (event: MouseEvent<HTMLButtonElement>) => {
    event.stopPropagation();
    onPeek(name, full(), event.currentTarget);
  };
  const peekButton = (full: () => string) => (
    <IconButton size="xs" className="icon-btn-raised peek-btn" tabIndex={-1} label={t("peek.show", { name })} icon={RiExpandDiagonal2Line} onClick={peek(full)} />
  );
  switch (view.kind) {
    case "empty":
      return <td className={fieldKind(field) === "number" ? "num" : undefined}><span className="na">{t("common.na")}</span></td>;
    case "number":
      return <td className="num">{view.text}</td>;
    case "bool":
      return <td className={view.value ? undefined : "cell-false"}>{String(view.value)}</td>;
    case "date":
      return <td title={view.title}>{view.text}</td>;
    case "json":
      return (
        <td className="cell-json cell-long">
          <span className="cell-text">{view.text}</span>
          {peekButton(() => stringify(value, null, 2) ?? "")}
        </td>
      );
    case "chips":
      return (
        <td>
          {view.items.map((item, index) => (
            <Badge key={index} className={view.mono ? "mono" : undefined} title={item}>{item}</Badge>
          ))}
          {view.more > 0 && <span className="na">+{view.more}</span>}
        </td>
      );
    case "relation": {
      const target = catalog.find((candidate) => candidate.id === field.relation?.targetCollectionId);
      const expanded = storedExpand ? undefined : record.expand?.[name];
      const related = Array.isArray(expanded) ? expanded : expanded ? [expanded] : [];
      const label = target ? labelField(target) : undefined;
      return (
        <td>
          {view.ids.slice(0, 3).map((id) => {
            const text = recordLabel(related.find((item) => item.id === id), label, id);
            return <Badge key={id} className={text === id ? "mono" : undefined} title={id}>{text}</Badge>;
          })}
          {view.ids.length > 3 && <span className="na">+{view.ids.length - 3}</span>}
        </td>
      );
    }
    case "file":
      return <FileCell collection={collection} record={record.id} field={field.name} settled={settled} />;
    case "text":
      return (
        <td className={view.text.length > longText ? "cell-long" : undefined}>
          <span className="cell-text">{view.text}</span>
          {view.text.length > longText && peekButton(() => (typeof value === "string" ? value : String(stringify(value))))}
        </td>
      );
  }
});

function FileCell({ collection, record, field, settled }: { collection: string; record: string; field: string; settled: boolean }) {
  // Kept fresh by the list page that carried it (a refetch reseeds it), so scrolling back never asks per row.
  const files = useQuery({ ...recordFilesQuery(collection, record, field), enabled: settled, staleTime: Infinity });
  const items = files.data ?? [];
  return (
    <td>
      <span className="cell-files">
        {items.slice(0, 3).map((file) => (
          <FileThumb key={file.id} file={file} active={settled} />
        ))}
        {items.length > 3 && <span className="na">+{items.length - 3}</span>}
        {files.data && items.length === 0 && <span className="na">–</span>}
      </span>
    </td>
  );
}
