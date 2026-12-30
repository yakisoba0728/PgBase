import { useState, type ReactNode } from "react";
import { Menu, Popover as StratumPopover } from "@yakihyuk0728/stratum-ui";
import type { RemixiconComponentType } from "@remixicon/react";

interface PopoverProps {
  label: string;
  icon: RemixiconComponentType;
  className?: string;
  buttonClassName?: string;
  /** Rendered only while open, so heavy content costs nothing when closed. */
  children: () => ReactNode;
}

export function Popover({ label, icon: Icon, className, buttonClassName = "icon-btn", children }: PopoverProps) {
  const [open, setOpen] = useState(false);
  return (
    <StratumPopover
      className={className}
      aria-label={label}
      onOpenChange={setOpen}
      content={open && children()}
      trigger={
        <button type="button" className={buttonClassName} aria-label={label} title={label} onClick={(event) => event.stopPropagation()}>
          <Icon size={16} aria-hidden />
        </button>
      }
    />
  );
}

interface DropdownProps {
  disabled?: boolean;
  label: string;
  icon: RemixiconComponentType;
  /** Shown as a muted heading inside the menu. */
  heading?: string;
  /** Visible text beside the icon; omitted, the button is icon-only. */
  text?: string;
  /** "start" for controls in the navigation column. */
  align?: "start" | "end";
  children: ReactNode;
}

/** A button that opens a menu of actions or choices (arrow keys move, Enter picks). */
export function Dropdown({ label, icon: Icon, heading, text, align = "end", disabled, children }: DropdownProps) {
  return (
    <Menu
      aria-label={label}
      align={align}
      trigger={
        <button type="button" disabled={disabled} className={text ? "dropdown-btn" : "icon-btn"} aria-label={text && text !== label ? `${label} ${text}` : label} title={text ? undefined : label}>
          <Icon size={16} aria-hidden />
          {text && <span className="dropdown-btn-text">{text}</span>}
        </button>
      }
    >
      {heading && <Menu.Label>{heading}</Menu.Label>}
      {children}
    </Menu>
  );
}

interface DropdownItemProps {
  onSelect: () => void;
  icon?: RemixiconComponentType;
  children: ReactNode;
}

export function DropdownItem({ onSelect, icon: Icon, children }: DropdownItemProps) {
  return <Menu.Item icon={Icon && <Icon size={16} aria-hidden />} onSelect={onSelect}>{children}</Menu.Item>;
}
