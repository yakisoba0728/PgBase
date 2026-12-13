import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import * as api from "../api/schema";
import * as download from "../app/download";
import * as toasts from "../components/Toast";
import { ApiError, parseJson, stringifyJson } from "../api/http";
import { setLanguage } from "../i18n";
import { SchemaExport } from "./SchemaExport";

afterEach(() => { cleanup(); vi.restoreAllMocks(); });

const document: api.SchemaDocument = { format: "pgbase.schema/v1", collections: [{ name: "posts", userAccess: false, rules: null }] };

function renderExport(path = "/schema-transfer") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([{ path: "*", element: <SchemaExport /> }], { initialEntries: [path] });
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  return client;
}

it("counts the collections actually shown and downloads the exact selection even with repeated skips", async () => {
  setLanguage("en");
  const schema = parseJson('{"format":"pgbase.schema/v1","collections":[{"name":"posts"},{"name":"tags","fields":[{"name":"amount","type":"numeric","default":9007199254740993}]}]}') as api.SchemaDocument;
  vi.spyOn(api, "exportSchema").mockResolvedValue(schema);
  const save = vi.spyOn(download, "downloadJson").mockImplementation(() => {});
  const client = renderExport("/schema-transfer?skip=posts,posts,unknown");
  expect(await screen.findByText("1 of 2 collections")).toBeInTheDocument();
  expect(screen.getByRole("checkbox", { name: "posts" })).not.toBeChecked();
  expect(screen.getByRole("checkbox", { name: "tags" })).toBeChecked();
  const shown = screen.getByText(/9007199254740993/).textContent;
  fireEvent.click(screen.getByRole("button", { name: "Download" }));
  expect(save).toHaveBeenCalledWith("pgbase-schema.json", { ...schema, collections: [schema.collections![1]] });
  expect(stringifyJson(save.mock.calls[0][1], 2)).toBe(shown);
  client.clear();
});

it("reports a local JSON download failure and lets the same file be saved again", async () => {
  setLanguage("en");
  vi.spyOn(api, "exportSchema").mockResolvedValue(document);
  const save = vi.spyOn(download, "downloadJson").mockImplementationOnce(() => { throw new Error("save failed"); }).mockImplementation(() => {});
  const notify = vi.spyOn(toasts, "toast").mockImplementation(() => {});
  const client = renderExport();
  const button = await screen.findByRole("button", { name: "Download" });
  fireEvent.click(button);
  expect(notify).toHaveBeenCalledWith(expect.any(String), "danger");
  fireEvent.click(button);
  expect(save).toHaveBeenCalledTimes(2);
  expect(save).toHaveBeenLastCalledWith("pgbase-schema.json", document);
  expect(notify).toHaveBeenCalledOnce();
  client.clear();
});

it("reports a local save failure after the types were generated", async () => {
  setLanguage("en");
  vi.spyOn(api, "exportSchema").mockResolvedValue(document);
  vi.spyOn(api, "downloadSchemaTypes").mockResolvedValue(new Blob(["type Posts = {};"]));
  vi.spyOn(download, "downloadBlob").mockImplementation(() => { throw new Error("save failed"); });
  const notify = vi.spyOn(toasts, "toast").mockImplementation(() => {});
  const client = renderExport();
  const button = await screen.findByRole("button", { name: "TypeScript types" });
  fireEvent.click(button);
  await waitFor(() => expect(notify).toHaveBeenCalledWith(expect.any(String), "danger"));
  await waitFor(() => expect(button).toBeEnabled());
  client.clear();
});

it("downloads generated TypeScript and Dart types from the server", { timeout: 15000 }, async () => {
  setLanguage("en");
  vi.spyOn(api, "exportSchema").mockResolvedValue(document);
  const typesTs = new Blob(["export type Collections = {};\n"]);
  const typesDart = new Blob(["const pgBaseCollectionNames = <String>[];\n"]);
  const fetchTypes = vi.spyOn(api, "downloadSchemaTypes").mockImplementation(async (lang) => (lang === "ts" ? typesTs : typesDart));
  const save = vi.spyOn(download, "downloadBlob").mockImplementation(() => {});
  const client = renderExport();

  fireEvent.click(await screen.findByRole("button", { name: "TypeScript types" }, { timeout: 5000 }));
  await waitFor(() => expect(save).toHaveBeenCalledWith("pgbase-types.ts", typesTs));
  fireEvent.click(screen.getByRole("button", { name: "Dart types" }));
  await waitFor(() => expect(save).toHaveBeenCalledWith("pgbase_types.dart", typesDart));
  expect(fetchTypes.mock.calls.map(([lang]) => lang)).toEqual(["ts", "dart"]);
  client.clear();
});

it("reports a failed type download instead of saving a file", { timeout: 15000 }, async () => {
  setLanguage("en");
  vi.spyOn(api, "exportSchema").mockResolvedValue(document);
  vi.spyOn(api, "downloadSchemaTypes").mockRejectedValue(new ApiError(403, "forbidden", "Forbidden"));
  const save = vi.spyOn(download, "downloadBlob").mockImplementation(() => {});
  const notify = vi.spyOn(toasts, "toast").mockImplementation(() => {});
  const client = renderExport();

  fireEvent.click(await screen.findByRole("button", { name: "TypeScript types" }, { timeout: 5000 }));
  await waitFor(() => expect(notify).toHaveBeenCalledWith(expect.any(String), "danger"));
  expect(save).not.toHaveBeenCalled();
  client.clear();
});

it("labels the type downloads in Korean", { timeout: 15000 }, async () => {
  setLanguage("ko");
  vi.spyOn(api, "exportSchema").mockResolvedValue(document);
  const client = renderExport();
  expect(await screen.findByRole("button", { name: "TypeScript 타입" }, { timeout: 5000 })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Dart 타입" })).toBeInTheDocument();
  setLanguage("en");
  client.clear();
});
