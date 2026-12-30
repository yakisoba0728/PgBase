import type { MessageKey } from "../i18n";

const recordViews = ["schema", "rules", "api"] as const;
const authViews = ["policy", "providers", "tokens", "mail"] as const;
type RecordView = (typeof recordViews)[number];
export type AuthView = (typeof authViews)[number];

export function isRecordView(value: unknown): value is RecordView {
  return recordViews.some((view) => view === value);
}

export function isAuthView(value: unknown): value is AuthView {
  return authViews.some((view) => view === value);
}

/** Records and sign-in policy use the collection URL with no tab suffix. */
export function collectionURL(name: string, view?: RecordView) {
  const base = `/collections/${encodeURIComponent(name)}`;
  return view ? `${base}/${view}` : base;
}

export const authRoot = "/auth/collections";
export function authCollectionURL(name: string, view: AuthView = "policy") {
  const base = `${authRoot}/${encodeURIComponent(name)}`;
  return view === "policy" ? base : `${base}/${view}`;
}

type Translate = (key: MessageKey) => string;

// Navigation and pending screens must agree on both the order and the selected link.
export function collectionTabs(t: Translate, name: string) {
  return [
    { to: collectionURL(name), label: t("tab.records"), end: true },
    ...recordViews.map((view) => ({ to: collectionURL(name, view), label: t(`tab.${view}`) })),
  ];
}

export function authCollectionTabs(t: Translate, name: string) {
  return authViews.map((view) => ({
    to: authCollectionURL(name, view), label: t(`auth.tab.${view}`), end: view === "policy",
  }));
}
