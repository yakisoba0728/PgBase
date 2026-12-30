import { Dialog } from "@yakihyuk0728/stratum-ui";
import { useEffect, useRef, useState, type ComponentProps, type ReactNode } from "react";
import { useT } from "../i18n";
import { Button } from "./Button";
import { CopyButton } from "./CopyButton";
import { Field, Textarea } from "./Field";
import { Notice } from "./Feedback";
import { raiseToasts } from "./Toast";

type ModalProps = Omit<ComponentProps<typeof Dialog>, "open" | "onClose" | "onOpenChange"> & {
  open: boolean;
  onClose: () => void;
};

/** A modal can cover even a toast in the top layer. Mount notifications
 * inside the active dialog and discard sensitive children as soon as it closes. */
export function Modal({ open, onClose, children, ...props }: ModalProps) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    if (open && ref.current) return raiseToasts(ref.current);
  }, [open]);
  return (
    <Dialog ref={ref} open={open} onOpenChange={(next) => { if (!next) onClose(); }} {...props}>
      {open && children}
    </Dialog>
  );
}

export function TaskDialog({ open, title, onClose, children }: { open: boolean; title: string; onClose: () => void; children: ReactNode }) {
  return (
    <Modal open={open} onClose={onClose} className="task-dialog">
      <Dialog.Body>
        <Dialog.Title>{title}</Dialog.Title>
        {children}
      </Dialog.Body>
    </Modal>
  );
}

interface ConfirmDialogProps {
  open: boolean;
  title: string;
  message?: ReactNode;
  confirmLabel?: string;
  danger?: boolean;
  busy?: boolean;
  /** Keeps the confirm button off until a condition holds (e.g. an acknowledgement). */
  confirmDisabled?: boolean;
  /** High-risk actions: the confirm button stays off until this exact text (a name, an email) is typed. */
  typed?: { phrase: string; label: string };
  /** Extra content below the message. */
  children?: ReactNode;
  onConfirm: () => void;
  onCancel: () => void;
}

/** The one confirmation: Cancel is focused first; dangerous actions use the danger button and, at the highest risk, a typed phrase. */
export function ConfirmDialog({ open, title, message, confirmLabel, danger, busy, confirmDisabled, typed, children, onConfirm, onCancel }: ConfirmDialogProps) {
  const t = useT();
  const [text, setText] = useState("");
  useEffect(() => {
    if (!open) setText("");
  }, [open]);
  const locked = Boolean(confirmDisabled) || (typed !== undefined && text.trim() !== typed.phrase);
  return (
    <Modal open={open} onClose={onCancel}>
      <Dialog.Body>
        <Dialog.Title>{title}</Dialog.Title>
        {message && <Dialog.Description>{message}</Dialog.Description>}
        {children}
        {typed && (
          <Field
            label={typed.label}
            mono
            data-autofocus=""
            autoComplete="off"
            spellCheck={false}
            value={text}
            onChange={(event) => setText(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && !event.nativeEvent.isComposing && !locked && !busy) onConfirm();
            }}
          />
        )}
      </Dialog.Body>
      <Dialog.Actions>
        <Button variant="secondary" onClick={onCancel} data-autofocus={typed ? undefined : ""}>{t("common.cancel")}</Button>
        <Button variant={danger ? "danger" : "primary"} loading={busy} disabled={locked} onClick={onConfirm}>
          {confirmLabel ?? t("common.confirm")}
        </Button>
      </Dialog.Actions>
    </Modal>
  );
}

/** Shows a secret once, with copy; the caller drops the value on close. */
export function SecretView({ label, value, warning, details, onDone }: { label: string; value: string; warning: string; details?: ReactNode; onDone: () => void }) {
  const t = useT();
  return (
    <>
      <Notice role="note">{warning}</Notice>
      <label className="secret-box">
        <span className="visually-hidden">{label}</span>
        <Textarea mono readOnly rows={4} value={value} spellCheck={false} autoComplete="off" onFocus={(event) => event.currentTarget.select()} />
      </label>
      {details}
      <div className="modal-actions">
        <CopyButton text value={value} />
        <Button onClick={onDone}>{t("common.done")}</Button>
      </div>
    </>
  );
}
