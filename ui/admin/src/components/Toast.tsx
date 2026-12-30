import { useEffect, type CSSProperties } from "react";
import { createPortal, flushSync } from "react-dom";
import { RiCheckboxCircleFill, RiCloseLine, RiErrorWarningFill, RiInformationFill } from "@remixicon/react";
import { createStore } from "../app/store";
import { useT } from "../i18n";
import { IconButton } from "./Button";

interface ToastAction {
  label: string;
  run: () => void;
}

interface ToastItem {
  id: number;
  message: string;
  tone: "success" | "info" | "danger";
  action?: ToastAction;
}

const icons = { success: RiCheckboxCircleFill, info: RiInformationFill, danger: RiErrorWarningFill };

const store = createStore<ToastItem[]>([]);
// Open modal dialogs, newest last. A modal makes everything outside it inert and covers it, top layer included,
// so while one is open the toast is drawn inside it (fixed to the viewport's bottom centre) where it can be seen and dismissed.
const layers = createStore<HTMLDialogElement[]>([]);

/** Called by Modal when a modal dialog opens; the returned function is called when it closes. */
export function raiseToasts(dialog: HTMLDialogElement): () => void {
  layers.set([...layers.get().filter((open) => open !== dialog), dialog]);
  return () => layers.set(layers.get().filter((open) => open !== dialog));
}
let sequence = 0;
const timers = new Map<number, ReturnType<typeof setTimeout>>();

function hold(id: number) {
  clearTimeout(timers.get(id));
  timers.delete(id);
}

function dismiss(id: number) {
  hold(id);
  leave(() => {
    const rest = store.get().filter((item) => item.id !== id);
    store.set(rest);
    // The one waiting underneath shows next, with its full time.
    const next = rest.at(-1);
    if (next && !timers.has(next.id)) schedule(next);
  });
}

/** Removes a toast inside a view transition where there is one, so it can fade out (only the toast is named; clicks pass through). */
function leave(update: () => void) {
  // A hidden page skips transitions (and would reject them): update at once.
  if (typeof document.startViewTransition !== "function" || document.hidden) return update();
  const transition = document.startViewTransition(() => flushSync(update));
  transition.ready.catch(() => {});
}

const life = (item: ToastItem) => (item.action ? 8000 : 5000);

function schedule(item: ToastItem) {
  hold(item.id);
  timers.set(item.id, setTimeout(() => dismiss(item.id), life(item)));
}

/**
 * One short message: `success` for a finished action (the default), `info` for a neutral note, `danger` for a failure.
 * An action (e.g. Undo) keeps it up a little longer, and hover or focus keeps it up until left.
 * Only the newest shows: an error or an action underneath waits with its timer stopped, so it is never lost unseen;
 * a plain note underneath is replaced.
 */
export function toast(message: string, tone: ToastItem["tone"] = "success", action?: ToastAction): void {
  const waiting = store.get().filter((item) => {
    const keep = item.tone === "danger" || item.action !== undefined;
    hold(item.id);
    return keep;
  });
  const item = { id: ++sequence, message, tone, action };
  store.set([...waiting, item]);
  schedule(item);
}

export function ToastHost() {
  const t = useT();
  const items = store.use();
  const layer = layers.use().at(-1);
  // Moving to another layer remounts the toast, so a hover or focus hold never gets its leave or blur: start it again.
  useEffect(() => {
    const top = store.get().at(-1);
    if (top && !timers.has(top.id)) schedule(top);
  }, [layer]);
  const shown = items.slice(-1).map((item) => {
    const Icon = icons[item.tone];
    return (
      <div
        key={item.id}
        className={`pg-toast pg-toast-${item.tone}`}
        // A failure interrupts; the host region announces the rest politely.
        role={item.tone === "danger" ? "alert" : undefined}
        // The draining line under the message (overlays.css) runs as long as the timer.
        style={{ "--toast-life": `${life(item)}ms` } as CSSProperties}
        onMouseEnter={() => hold(item.id)}
        onFocus={() => hold(item.id)}
        onMouseLeave={(event) => !event.currentTarget.matches(":focus-within") && schedule(item)}
        onBlur={(event) => !event.currentTarget.matches(":hover") && schedule(item)}
      >
        <Icon className="pg-toast-icon" aria-hidden />
        <p title={item.message}>{item.message}</p>
        {item.action && (
          <button
            type="button"
            className="link pg-toast-action"
            onClick={() => {
              dismiss(item.id);
              item.action?.run();
            }}
          >
            {item.action.label}
          </button>
        )}
        <IconButton size="xs" label={t("common.dismiss")} icon={RiCloseLine} onClick={() => dismiss(item.id)} />
      </div>
    );
  });
  return (
    <>
      {/* The band keeps its place in the shell either way, so nothing moves when a dialog opens or closes. */}
      <section className="toasts" role="status" aria-live="polite" aria-label={t("common.notifications")}>
        {!layer && shown}
      </section>
      {layer && createPortal(<section className="toasts" role="status" aria-live="polite" aria-label={t("common.notifications")}>{shown}</section>, layer)}
    </>
  );
}
