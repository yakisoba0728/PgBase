import { AppShell as StratumShell } from "@yakihyuk0728/stratum-ui";
import { lazy, Suspense, useEffect, useMemo, useState } from "react";
import { Outlet, useLocation, useMatches } from "react-router";
import { ScreenEntrance } from "../components/Page";
import { PageSkeleton } from "../components/PageSkeleton";
import { renderRouteLink } from "../components/RouteLink";
import { useT } from "../i18n";
import { AppNav } from "./AppNav";
import { useHelp, usePalette, useSmallScreen } from "./shell";
import { useShellShortcuts } from "./shortcuts";
import { readStorage, writeStorage } from "./store";

const Overlays = lazy(() => import("./CommandPalette").then((module) => ({ default: module.ShellOverlays })));
const railKey = "pgbase.nav";

export function AppShell() {
  const t = useT();
  const { pathname } = useLocation();
  const small = useSmallScreen();
  const [drawer, setDrawer] = useState(false);
  const [rail, setRail] = useState(() => readStorage(railKey) === "rail");
  useEffect(() => setDrawer(false), [pathname]);
  useShellShortcuts();
  return (
    <>
      <StratumShell
        className="app"
        rail={rail}
        onRailChange={(next) => {
          writeStorage(railKey, next ? "rail" : "full");
          setRail(next);
        }}
        drawerOpen={drawer}
        onDrawerOpenChange={setDrawer}
        drawerLabel={t("nav.main")}
        menuLabel={t("nav.open")}
        renderLink={renderRouteLink}
        sidebar={<AppNav rail={rail && !small} />}
      >
        <ScreenOutlet />
      </StratumShell>
      <ShellDialogs />
    </>
  );
}

// Keep the page mounted across its own tabs. A new collection gets a fresh
// Suspense boundary so neither its previous data nor its draft can bleed over.
function ScreenOutlet() {
  const match = useMatches().at(-1);
  const { tab, "*": rest, ...params } = match?.params ?? {};
  const screenKey = `${match?.id}:${JSON.stringify(params)}`;
  const entrance = useMemo(() => ({ current: false }), [screenKey]);
  return (
    <ScreenEntrance value={entrance}>
      <Suspense key={screenKey} fallback={<PageSkeleton />}>
        <Outlet />
      </Suspense>
    </ScreenEntrance>
  );
}

// Load once on demand and keep the native dialogs mounted to restore focus.
function ShellDialogs() {
  const palette = usePalette();
  const help = useHelp();
  const [mounted, setMounted] = useState(false);
  if (!mounted && (palette || help)) setMounted(true);
  return mounted ? <Suspense><Overlays /></Suspense> : null;
}
