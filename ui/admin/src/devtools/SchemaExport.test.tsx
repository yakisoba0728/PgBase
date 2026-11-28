import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import * as api from "../api/schema";
import * as download from "../app/download";
import * as toasts from "../components/Toast";
import { ApiError } from "../api/http";
import { setLanguage } from "../i18n";
import { SchemaExport } from "./SchemaExport";

afterEach(() => { cleanup(); vi.restoreAllMocks(); });

const document: api.SchemaDocument = { format: "pgbase.schema/v1", collections: [{ name: "posts", userAccess: false, rules: null }] };

function renderExport() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([{ path: "*", element: <SchemaExport /> }], { initialEntries: ["/schema-transfer"] });
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  return client;
}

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
