import { expect, it } from "vitest";
import { authCollectionTabs, collectionTabs, isAuthView, isRecordView } from "./collectionRoutes";

it("builds canonical tab destinations from the encoded collection name", () => {
  const text = (key: string) => key;
  const records = collectionTabs(text, "posts 1");
  expect(records.map(({ to }) => to)).toEqual([
    "/collections/posts%201", "/collections/posts%201/schema", "/collections/posts%201/rules", "/collections/posts%201/api",
  ]);
  const auth = authCollectionTabs(text, "a/b");
  expect(auth.map(({ to }) => to)).toEqual([
    "/auth/collections/a%2Fb", "/auth/collections/a%2Fb/providers", "/auth/collections/a%2Fb/tokens", "/auth/collections/a%2Fb/mail",
  ]);
  for (const tabs of [records, auth]) expect(tabs.filter((tab) => "end" in tab && tab.end)).toEqual([tabs[0]]);
});

it("only accepts known view names from storage or links", () => {
  expect(isRecordView("schema")).toBe(true);
  expect(isRecordView("records")).toBe(false);
  expect(isRecordView("schema/notes")).toBe(false);
  expect(isAuthView("policy")).toBe(true);
  expect(isAuthView("schema")).toBe(false);
});
