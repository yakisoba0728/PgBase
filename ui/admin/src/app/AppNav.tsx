import { Nav } from "@yakihyuk0728/stratum-ui";
import type { SyntheticEvent } from "react";
import { useHref } from "react-router";
import { RiPuzzle2Line, RiSearchLine } from "@remixicon/react";
import { CollectionNav } from "../collections/CollectionNav";
import { BrandMark } from "../components/BrandMark";
import { NavGroup, NavItem } from "../components/Nav";
import { useT } from "../i18n";
import { useExtensionScreens } from "./extensionRegistry";
import { keyLabel } from "./keys";
import { AccountMenu, LanguageMenu, ThemeMenu } from "./menus";
import { navGroups } from "./navigation";
import { navTarget, warmPath } from "./prefetch";
import { RunningFeed } from "./RunningFeed";
import { setPalette } from "./shell";

export function AppNav({ rail }: { rail: boolean }) {
  const t = useT();
  const screens = useExtensionScreens();
  const base = useHref("/").replace(/\/$/, "");
  // Start the screen and its first list together on keyboard or pointer intent.
  const warm = (event: SyntheticEvent) => {
    const link = (event.target as HTMLElement).closest("a");
    if (link?.pathname.startsWith(base)) warmPath(navTarget(link.pathname.slice(base.length)), link.search);
  };
  const shortcut = keyLabel("mod+k").join("");
  return (
    <Nav aria-label={t("nav.main")} onPointerOver={warm} onFocus={warm}>
      <Nav.Brand href="/" mark={<BrandMark />} closeLabel={t("common.close")}>PgBase</Nav.Brand>
      <div className="command-launch">
        <Nav.Item icon={<RiSearchLine aria-hidden />} label={t("palette.open")} badge={<kbd>{shortcut}</kbd>}
          aria-keyshortcuts="Control+k Meta+k" aria-label={rail ? t("palette.open") : undefined} onSelect={() => setPalette(true)} />
      </div>
      <Nav.List>
        <CollectionNav rail={rail} />
        {navGroups.map((group) => (
          <NavGroup key={group.label} title={t(group.label)}>
            {group.items.map((item) => (
              <NavItem key={item.path} to={`/${item.path}`} icon={item.icon}>{t(item.label)}</NavItem>
            ))}
          </NavGroup>
        ))}
        {screens.length > 0 && (
          <NavGroup title={t("nav.extensions")}>
            {screens.map((screen) => (
              <NavItem key={screen.id} to={`/ext/${screen.id}`} icon={RiPuzzle2Line}>{screen.label}</NavItem>
            ))}
          </NavGroup>
        )}
      </Nav.List>
      <RunningFeed />
      <Nav.Footer>
        <Nav.RailToggle collapseLabel={t("nav.collapse")} expandLabel={t("nav.expand")} />
        <div className="nav-bottom">
          <AccountMenu />
          <LanguageMenu />
          <ThemeMenu />
        </div>
      </Nav.Footer>
    </Nav>
  );
}
