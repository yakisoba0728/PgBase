import { createContext, useContext, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { PageHeader, Tabs } from "@yakihyuk0728/stratum-ui";
import { useLocation } from "react-router";
import { useT } from "../i18n";
import { renderRouteLink } from "./RouteLink";

interface PageProps {
  title: ReactNode;
  /** Muted context before the title, e.g. the collection type. */
  crumb?: ReactNode;
  actions?: ReactNode;
  /** Sub-views; each is a route, so the active tab lives in the URL. */
  tabs?: { to: string; label: string; end?: boolean }[];
  children: ReactNode;
}

/** Per screen (AppShell): set once a page of it has shown, so the page replacing its skeleton fades in without the entrance. */
export const ScreenEntrance = createContext<{ current: boolean } | null>(null);

export function Page({ title, crumb, actions, tabs, children }: PageProps) {
  const t = useT();
  const entrance = useContext(ScreenEntrance);
  const [handoff] = useState(() => entrance?.current ?? false);
  useLayoutEffect(() => {
    if (entrance) entrance.current = true;
  }, [entrance]);
  // A sibling tab (or sub-path) replacing the body cross-fades it: the attribute alternates so the animation restarts.
  const { pathname } = useLocation();
  const [swap, setSwap] = useState({ pathname, parity: 0 });
  if (swap.pathname !== pathname) setSwap({ pathname, parity: swap.parity + 1 });
  // Which way the body slides in: from the right for a tab to the right of the last one, from the left otherwise.
  const body = useRef<HTMLDivElement>(null);
  const lastTab = useRef(-1);
  const index = tabs?.findIndex(({ to, end }) => pathname === to || (!end && pathname.startsWith(to + "/"))) ?? -1;
  useLayoutEffect(() => {
    const from = lastTab.current;
    lastTab.current = index;
    body.current?.style.setProperty("--swap-dir", from < 0 || index < 0 ? "0" : String(Math.sign(index - from)));
  }, [index]);
  return (
    <>
      <PageHeader
        title={title}
        breadcrumb={crumb && <div className="crumb">{crumb}</div>}
        actions={actions}
        data-handoff={handoff ? "" : undefined}
        tabs={tabs && (
          <Tabs value={tabs[index]?.to ?? ""}>
            <Tabs.List links renderLink={renderRouteLink} aria-label={t("nav.views")}>
              {tabs.map((tab) => <Tabs.Tab key={tab.to} value={tab.to} href={tab.to}>{tab.label}</Tabs.Tab>)}
            </Tabs.List>
          </Tabs>
        )}
      />
      <div ref={body} className="page-body" data-swap={swap.parity ? (swap.parity % 2 ? "a" : "b") : undefined}>{children}</div>
    </>
  );
}
