import { SplitView as StratumSplit, useSplitView } from "@yakihyuk0728/stratum-ui";
import { useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { RiCloseLine } from "@remixicon/react";
import { useSmallScreen } from "../app/shell";
import { readStorage, writeStorage } from "../app/store";
import { useT } from "../i18n";
import { IconButton } from "./Button";
import { CopyButton } from "./CopyButton";

const storageKey = "pgbase.split";
const focusable = "a[href], button, input, select, textarea, summary, [tabindex], [contenteditable='true']";

interface SplitViewProps {
  list: ReactNode;
  /** The detail pane; null closes it. */
  pane: ReactNode | null;
  paneLabel: string;
  /** Called on Escape while no dialog or menu is open. */
  onClose: () => void;
}

/** The route owns which detail is open and any unsaved-change guard.
 * Stratum handles resizing, the sheet gesture, Escape and focus return. */
export function SplitView({ list, pane, paneLabel, onClose }: SplitViewProps) {
  const [width, setWidth] = useState(() => {
    const saved = Number(readStorage(storageKey));
    return Number.isFinite(saved) && saved > 0 ? saved : 520;
  });
  const root = useRef<HTMLDivElement>(null);
  const panel = useRef<HTMLElement>(null);
  const open = pane !== null;
  const small = useSmallScreen();

  useLayoutEffect(() => {
    const sheet = panel.current;
    if (!open || !small || !sheet || !root.current) return;
    // The library covers the list. PgBase also has a page toolbar and shell
    // outside the split view, which must stay out of the sheet's tab order.
    const covered: Element[] = [];
    for (let child: Element = root.current; child.parentElement && child !== document.body; child = child.parentElement) {
      for (const sibling of child.parentElement.children) {
        if (sibling === child || sibling.hasAttribute("inert")) continue;
        sibling.setAttribute("inert", "");
        covered.push(sibling);
      }
    }
    if (sheet === document.activeElement || !sheet.contains(document.activeElement)) {
      (sheet.querySelector<HTMLElement>("button:enabled, input:enabled, select:enabled, textarea:enabled, [tabindex='0']") ?? sheet).focus();
    }
    return () => {
      for (const sibling of covered) sibling.removeAttribute("inert");
    };
  }, [open, small]);

  return (
    <StratumSplit
      ref={root}
      open={open}
      onOpenChange={(next) => { if (!next) onClose(); }}
      size={width}
      defaultSize={520}
      onSizeChange={setWidth}
      onSizeCommit={(next) => writeStorage(storageKey, String(next))}
    >
      <StratumSplit.List>{list}</StratumSplit.List>
      <StratumSplit.Pane
        ref={panel}
        aria-label={paneLabel}
        aria-hidden={!open || undefined}
        onKeyDown={small ? wrapTab : undefined}
      >
        <PaneContent>{pane}</PaneContent>
      </StratumSplit.Pane>
    </StratumSplit>
  );
}

// The slot animates out. Editors, subscriptions and draft guards must unmount
// as soon as the route closes, even if the sheet is still visible.
function PaneContent({ children }: { children: ReactNode }) {
  return useSplitView().open ? children : null;
}

function wrapTab(event: KeyboardEvent<HTMLElement>) {
  if (event.key !== "Tab" || event.defaultPrevented || event.nativeEvent.isComposing) return;
  if (!(event.target instanceof HTMLElement) || event.target.closest("dialog[open], [popover]")) return;
  const targets = [...event.currentTarget.querySelectorAll<HTMLElement>(focusable)].filter(
    (element) => element.tabIndex >= 0 && !element.matches(":disabled") && !element.closest("[inert]") && element.getClientRects().length,
  );
  const first = targets[0], last = targets.at(-1);
  if (!first || document.activeElement === event.currentTarget || event.target === (event.shiftKey ? first : last)) {
    event.preventDefault();
    (event.shiftKey ? last : first)?.focus();
  }
}

interface PaneHeaderProps {
  title: ReactNode;
  /** Ids and other machine values are set in monospace. */
  mono?: boolean;
  /** A value worth copying from the header (the record or user id). */
  copy?: { label: string; value: string };
  /** Extra header actions, placed before Close. */
  children?: ReactNode;
  /** Omitted for panes that are not dismissible. */
  onClose?: () => void;
}

/** The one detail-pane header: title, optional copy, actions, then Close (Esc does the same). */
export function PaneHeader({ title, mono, copy, children, onClose }: PaneHeaderProps) {
  const t = useT();
  return (
    <header className="pane-header">
      <h2 className={mono ? "pane-title mono" : "pane-title"}>{title}</h2>
      {copy && <CopyButton label={copy.label} value={copy.value} />}
      {children}
      {onClose && <IconButton label={t("common.close")} icon={RiCloseLine} onClick={onClose} />}
    </header>
  );
}
