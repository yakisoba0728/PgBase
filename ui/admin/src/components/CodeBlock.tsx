import { CopyButton } from "./CopyButton";

interface CodeBlockProps {
  /** One text, or several statements where some are marked dangerous. */
  text: string | { text: string; danger?: boolean }[];
  /** Accessible name of the scroll area. */
  label: string;
  /** Wraps long lines (SQL); JSON keeps its layout and scrolls sideways. */
  wrap?: boolean;
}

/** Stratum's code block with a named scroll region, PgBase clipboard feedback
 * and a separate warning for each destructive statement in a schema plan. */
export function CodeBlock({ text, label, wrap }: CodeBlockProps) {
  const parts = typeof text === "string" ? [{ text }] : text;
  return (
    <div className="code-block" data-wrap={wrap ? "" : undefined}>
      <pre className="code-block-pre" tabIndex={0} role="region" aria-label={label}>
        <code>
          {parts.map((part, position) => (
            <span key={position} className="code-line" data-danger={part.danger ? "" : undefined}>{part.text}</span>
          ))}
        </code>
      </pre>
      <CopyButton size="xs" className="code-block-copy" value={() => typeof text === "string" ? text : text.map((part) => part.text).join(";\n\n")} />
    </div>
  );
}
