import { Nav, Spinner } from "@yakihyuk0728/stratum-ui";
import type { MouseEvent, ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import type { RemixiconComponentType } from "@remixicon/react";

export function NavGroup({ title, action, children }: { title: string; action?: ReactNode; children: ReactNode }) {
  if (!action) return <Nav.Section label={title} role="navigation" aria-label={title}>{children}</Nav.Section>;
  return (
    <nav className="nav-group" aria-label={title}>
      <div className="nav-group-title">
        <span>{title}</span>
        {action}
      </div>
      {children}
    </nav>
  );
}

interface NavItemProps {
  to: string;
  icon: RemixiconComponentType;
  className?: string;
  /** Where a plain click goes instead of `to` (which still decides the active state). */
  target?: () => string;
  /** Accessible name when the visible text repeats another entry's. */
  label?: string;
  children: ReactNode;
}

/** Keep the current marker on the collection while navigating its subviews. */
export function NavItem({ to, icon: Icon, className, target, label, children }: NavItemProps) {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const onClick = (event: MouseEvent) => {
    if (!target || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    void navigate(target());
  };
  return (
    <Nav.Item
      href={to}
      current={pathname === to || pathname.startsWith(to + "/")}
      icon={<Icon size={16} aria-hidden />}
      label={children}
      aria-label={label}
      className={className}
      onClick={onClick}
    />
  );
}

interface RunningOperation {
  id: string;
  label: string;
  /** Short progress text such as "42%". */
  progress?: string;
  /** The screen that shows the operation. */
  href?: string;
  /** Stalled until someone acts (no spinner, warning colour). */
  attention?: boolean;
}

/** Slim list of long-running work (schema apply, file migration, backup); hidden when idle. */
export function RunningOperations({ label, items }: { label: string; items: RunningOperation[] }) {
  if (items.length === 0) return null;
  return (
    <section className="nav-ops" aria-label={label} aria-live="polite">
      {items.map((item) => {
        const content = (
          <>
            {item.attention ? <span className="dot" data-tone="warning" aria-hidden /> : <Spinner size="sm" aria-hidden />}
            <span className="nav-label">{item.label}</span>
            {item.progress && <span className="nav-op-progress">{item.progress}</span>}
          </>
        );
        return item.href ? (
          <Link key={item.id} to={item.href} className="nav-op" title={item.label}>{content}</Link>
        ) : (
          <div key={item.id} className="nav-op" title={item.label}>{content}</div>
        );
      })}
    </section>
  );
}
