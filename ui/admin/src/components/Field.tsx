import type { ComponentProps, ReactNode, Ref } from "react";
import {
  Checkbox as StratumCheckbox,
  Field as StratumField,
  Input as StratumInput,
  PasswordInput,
  Textarea as StratumTextarea,
  useFieldContext,
} from "@yakihyuk0728/stratum-ui";
import { RiSearchLine, type RemixiconComponentType } from "@remixicon/react";
import { useT } from "../i18n";
import { DateTimeInput, type DateTimeInputProps } from "./DateTimeInput";

interface ControlLook {
  size?: "md" | "sm";
  mono?: boolean;
  invalid?: boolean;
  className?: string;
}

function controlClass(mono?: boolean, className?: string) {
  return [mono && "mono", className].filter(Boolean).join(" ");
}

type InputProps = Omit<ComponentProps<"input">, "size"> & ControlLook;
type SelectProps = Omit<ComponentProps<"select">, "size"> & ControlLook & { rows?: number };
type TextareaProps = ComponentProps<"textarea"> & Omit<ControlLook, "size">;

export function Input({ mono, invalid, className, ...rest }: InputProps) {
  return <StratumInput className={controlClass(mono, className)} aria-invalid={invalid || undefined} {...rest} />;
}

// Native selects preserve multiple values, FormData and the caller's change events.
export function Select({ size, rows, mono, invalid, className, ...rest }: SelectProps) {
  const field = useFieldContext();
  const classes = ["field-control", size === "sm" && "control-sm", controlClass(mono, className)];
  return (
    <select size={rows} className={classes.filter(Boolean).join(" ")}
      id={field?.id} required={field?.required} aria-describedby={field?.describedBy}
      aria-invalid={invalid || field?.invalid || undefined} {...rest} />
  );
}

export function Textarea({ mono, invalid, className, rows, ...rest }: TextareaProps) {
  return <StratumTextarea minRows={rows} maxRows={Math.max(rows ?? 0, 10)} className={controlClass(mono, className)} aria-invalid={invalid || undefined} {...rest} />;
}

interface Caption {
  label: string;
  icon?: RemixiconComponentType;
  hint?: ReactNode;
  error?: string;
  required?: boolean;
  aside?: ReactNode;
}

type Bare<T> = Omit<T, "className" | "size" | "invalid" | "required">;
type ControlProps =
  | ({ kind?: "input" } & Bare<InputProps>)
  | ({ kind: "textarea" } & Bare<TextareaProps>)
  | ({ kind: "select"; options: { value: string; label: string }[] } & Bare<SelectProps>)
  | ({ kind: "date" } & Omit<Bare<DateTimeInputProps>, "aria-describedby">);

export function Field({ label, icon: Icon, hint, error, required, aside, ...control }: Caption & ControlProps) {
  const caption = <>{Icon && <Icon size={14} aria-hidden />}{label}{aside && <span className="mono">{aside}</span>}</>;
  return (
    <StratumField className="field-wrap" label={caption} htmlFor={control.id} required={required}
      error={error} description={error ? undefined : hint}>
      <FieldControl {...control} />
    </StratumField>
  );
}

function FieldControl(props: ControlProps) {
  const field = useFieldContext();
  const t = useT();
  if (props.kind === "date") {
    const { kind, ...input } = props;
    return <DateTimeInput {...input} id={field?.id} required={field?.required} invalid={field?.invalid} aria-describedby={field?.describedBy} />;
  }
  if (props.kind === "select") {
    const { kind, options, ...select } = props;
    return (
      <Select {...select}>
        {options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
      </Select>
    );
  }
  if (props.kind === "textarea") {
    const { kind, ...area } = props;
    return <Textarea {...area} />;
  }
  const { kind, mono, type, ...input } = props;
  if (type === "password") {
    return <PasswordInput {...input} className={controlClass(mono)} revealLabel={t("field.reveal")} capsLockMessage={t("field.capsLock")} />;
  }
  return <Input {...input} type={type} mono={mono} />;
}

export function Checkbox(props: ComponentProps<typeof StratumCheckbox>) {
  return <StratumCheckbox className={props.label === undefined ? undefined : "checkbox"} {...props} />;
}

export function GroupCheckbox({ label, chosen, total, onChange }: { label: string; chosen: number; total: number; onChange: (on: boolean) => void }) {
  const all = total > 0 && chosen === total;
  return <StratumCheckbox aria-label={label} checked={all} disabled={!total} indeterminate={chosen > 0 && !all} onCheckedChange={onChange} />;
}

type SearchbarProps = Omit<InputProps, "className"> & {
  label: string;
  icon?: RemixiconComponentType;
  inputRef?: Ref<HTMLInputElement>;
  /** The screen's main filter: "/" focuses it. */
  primary?: boolean;
};

export function Searchbar({ label, icon: Icon = RiSearchLine, size, mono, invalid, inputRef, primary, children, type = "search", ...rest }: SearchbarProps) {
  return (
    <StratumInput
      ref={inputRef} type={type} size={size} className={controlClass(mono, "searchbar")}
      prefix={<Icon size={14} aria-hidden />} suffix={children} aria-label={label} placeholder={label}
      aria-invalid={invalid || undefined} data-filter={primary ? "" : undefined} spellCheck={false} autoComplete="off" {...rest}
    />
  );
}
