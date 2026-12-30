import { collectionURL } from "../app/collectionRoutes";
import { Skeleton } from "../components/Feedback";
import { useState } from "react";
import { useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { RiAddLine, RiDatabase2Line, RiEyeLine, RiTableLine, RiUser3Line } from "@remixicon/react";
import type { CollectionType } from "../api/collections";
import { IconButton } from "../components/Button";
import { Searchbar } from "../components/Field";
import { NavGroup, NavItem } from "../components/Nav";
import { useT } from "../i18n";
import { collectionsQuery } from "./queries";
import { collectionPath } from "../app/recent";

const collectionIcons: Record<CollectionType, typeof RiTableLine> = { base: RiTableLine, auth: RiUser3Line, view: RiEyeLine };

/** The Data group: every collection, filterable, with a "new collection" action. */
export function CollectionNav({ rail = false }: { rail?: boolean }) {
  const t = useT();
  const navigate = useNavigate();
  const [query, setQuery] = useState("");
  const { data, isPending, isError } = useQuery(collectionsQuery);
  if (rail) {
    return <NavItem to="/collections" icon={RiDatabase2Line}>{t("nav.collections")}</NavItem>;
  }
  const needle = query.trim().toLowerCase();
  const items = (data ?? []).filter((collection) => collection.name.toLowerCase().includes(needle));
  const add = <IconButton size="xs" label={t("collections.new")} icon={RiAddLine} onClick={() => navigate("/new-collection")} />;
  return (
    <NavGroup title={t("nav.data")} action={add}>
      <div className="nav-filter">
        <Searchbar
          size="sm"
          label={t("collections.filter")}
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          onKeyDown={(event) => {
            // Keep text navigation in the input without swallowing global shortcuts.
            if (["ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) event.stopPropagation();
          }}
        />
      </div>
      {items.map((collection) => (
        <NavItem key={collection.id} to={collectionURL(collection.name)} target={() => collectionPath(collection.name)} icon={collectionIcons[collection.type ?? "base"]}>
          {collection.name}
        </NavItem>
      ))}
      {isPending && <Skeleton variant="list" />}
      {isError && <div className="nav-empty">{t("collections.loadFailed")}</div>}
      {data && items.length === 0 && <div className="nav-empty">{t(needle ? "collections.noMatch" : "collections.empty")}</div>}
    </NavGroup>
  );
}
