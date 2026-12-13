import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import * as backups from "../api/backups";
import { advanceSession, ApiError } from "../api/http";
import { queryClient as appClient } from "../app/queries";
import * as storage from "../api/storage";
import * as system from "../api/system";
import { setLanguage } from "../i18n";
import { BackupsActions, BackupsView } from "./BackupsView";
import * as notifications from "../components/Toast";
import * as operations from "../app/operations";
import { backupJobQuery, runningBackupJobsQuery } from "./queries";

const entry: backups.BackupEntry = { id: "20261114-a1", createdAt: "2026-11-14T00:00:00Z", size: 2048, postgresqlMajor: 17 };
const job: backups.BackupJob = {
  id: "restore-in-progress", operation: "restore", backupId: entry.id, status: "running",
  phase: "validating_archive", createdAt: entry.createdAt, updatedAt: entry.createdAt,
};

function renderAt(search: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([{ path: "*", element: <BackupsView /> }], { initialEntries: [`/backups${search}`] });
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  return router;
}

beforeEach(() => {
  setLanguage("en");
  vi.spyOn(backups, "listBackups").mockResolvedValue([entry]);
  vi.spyOn(backups, "listRunningBackupJobs").mockResolvedValue([]);
  vi.spyOn(storage, "getBackupStorageSettings").mockResolvedValue({ driver: "local" } as storage.BackupStorageSettings);
  vi.spyOn(system, "getSettings").mockRejectedValue(new Error("not needed"));
});
afterEach(() => { cleanup(); operations.forgetOperations(); vi.restoreAllMocks(); });

function renderActions(search = "") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([{ path: "*", element: <><BackupsActions /><BackupsView /></> }], { initialEntries: [`/backups${search}`] });
  const rendered = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  return { client, router, ...rendered };
}

it.each(["same", "replacement"])("publishes a failed archive upload only into the %s administrator session", async (session) => {
  let fail!: (error: Error) => void;
  const upload = vi.spyOn(backups, "uploadBackup").mockImplementation(() => new Promise((_resolve, reject) => { fail = reject; }));
  const notify = vi.spyOn(notifications, "toast").mockImplementation(() => {});
  const { client, container } = renderActions();
  const invalidate = vi.spyOn(client, "invalidateQueries");
  await screen.findByRole("cell", { name: entry.id });
  fireEvent.change(container.querySelector("input[type=file]")!, { target: { files: [new File(["gz"], "late.tar.gz")] } });
  await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
  if (session === "replacement") advanceSession();
  fail(new Error("Previous administrator upload failure"));
  await waitFor(() => expect(client.getMutationCache().getAll().at(-1)?.state.status).toBe("error"));
  expect(notify).toHaveBeenCalledTimes(session === "same" ? 1 : 0);
  expect(invalidate).toHaveBeenCalledTimes(session === "same" ? 1 : 0);
  cleanup(); client.clear();
});

it("does not publish obsolete upload progress or select its archive after an identity change", async () => {
  let finish!: (entry: backups.BackupEntry) => void;
  let progress!: (fraction: number) => void;
  const upload = vi.spyOn(backups, "uploadBackup").mockImplementation((_file, _signal, onProgress) => {
    progress = onProgress!;
    return new Promise((resolve) => { finish = resolve; });
  });
  const notify = vi.spyOn(notifications, "toast").mockImplementation(() => {});
  const { client, router, container } = renderActions();
  const invalidate = vi.spyOn(client, "invalidateQueries");
  await screen.findByRole("cell", { name: entry.id });
  fireEvent.change(container.querySelector("input[type=file]")!, { target: { files: [new File(["gz"], "late.tar.gz")] } });
  await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
  act(() => progress(0.25));
  const before = container.querySelector("progress")?.getAttribute("value");
  advanceSession();
  act(() => progress(0.75));
  expect(container.querySelector("progress")?.getAttribute("value")).toBe(before);
  finish({ ...entry, id: "old-account-upload" });
  await waitFor(() => expect(client.getMutationCache().getAll().at(-1)?.state.status).toBe("error"));
  expect(router.state.location.search).toBe("");
  expect(notify).not.toHaveBeenCalled();
  expect(invalidate).not.toHaveBeenCalled();
  cleanup(); client.clear();
});

it.each(["create", "delete", "restore"] as const)("does not publish an obsolete %s receipt after an identity change", async (operation) => {
  let finish!: (value: backups.BackupJob) => void;
  const pending = new Promise<backups.BackupJob>((resolve) => { finish = resolve; });
  const call = operation === "create" ? vi.spyOn(backups, "createBackup").mockReturnValue(pending)
    : operation === "delete" ? vi.spyOn(backups, "deleteBackup").mockReturnValue(pending.then(() => undefined))
    : vi.spyOn(backups, "restoreBackup").mockReturnValue(pending);
  const notify = vi.spyOn(notifications, "toast").mockImplementation(() => {});
  const track = vi.spyOn(operations, "trackOperation");
  const { client, router } = renderActions(operation === "create" ? "" : `?backup=${entry.id}`);
  const invalidate = vi.spyOn(client, "invalidateQueries");
  await screen.findByRole("cell", { name: entry.id });
  if (operation === "create") fireEvent.click(screen.getByRole("button", { name: "Create backup" }));
  else {
    const pane = within(await screen.findByRole("region", { name: "Backup" }));
    const label = operation === "delete" ? "Delete" : "Restore";
    fireEvent.click(pane.getByRole("button", { name: label }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.change(dialog.getByRole("textbox", { name: /to confirm/ }), { target: { value: "pgbase-20261114-a1.tar.gz" } });
    fireEvent.click(dialog.getByRole("button", { name: label }));
  }
  await waitFor(() => expect(call).toHaveBeenCalledTimes(1));
  const before = router.state.location.search;
  advanceSession();
  finish({ id: "old-account-job", operation: operation === "restore" ? "restore" : "create", backupId: entry.id, status: "running", phase: "started", createdAt: "", updatedAt: "" });
  await waitFor(() => expect(client.getMutationCache().getAll().at(-1)?.state.status).toBe("error"));
  expect(client.getQueryData(backupJobQuery("old-account-job").queryKey)).toBeUndefined();
  expect(router.state.location.search).toBe(before);
  expect(track).not.toHaveBeenCalled();
  expect(notify).not.toHaveBeenCalled();
  expect(invalidate).not.toHaveBeenCalled();
  cleanup(); client.clear();
});

it("deletes an archive only after its file name is typed", async () => {
  const remove = vi.spyOn(backups, "deleteBackup").mockResolvedValue(undefined);
  renderAt(`?backup=${entry.id}`);
  const pane = within(await screen.findByRole("region", { name: "Backup" }));
  fireEvent.click(await pane.findByRole("button", { name: "Delete" }));
  const dialog = within(screen.getByRole("dialog"));
  const confirm = dialog.getByRole("button", { name: "Delete" });
  expect(confirm).toBeDisabled();
  fireEvent.change(dialog.getByRole("textbox", { name: "Type pgbase-20261114-a1.tar.gz to confirm" }), { target: { value: "pgbase-20261114-a1.tar.gz" } });
  fireEvent.click(confirm);
  await waitFor(() => expect(remove).toHaveBeenCalledWith(entry.id));
});

it("restores only after the file name is typed", async () => {
  const restore = vi.spyOn(backups, "restoreBackup").mockResolvedValue({ id: "job1", operation: "restore", backupId: entry.id, status: "running" } as backups.BackupJob);
  vi.spyOn(backups, "getBackupJob").mockResolvedValue({ id: "job1", operation: "restore", backupId: entry.id, status: "running" } as backups.BackupJob);
  renderAt(`?backup=${entry.id}`);
  fireEvent.click(await screen.findByRole("button", { name: "Restore" }));
  const dialog = within(screen.getByRole("dialog"));
  const confirm = dialog.getByRole("button", { name: "Restore" });
  fireEvent.change(dialog.getByRole("textbox", { name: /to confirm/ }), { target: { value: entry.id } });
  expect(confirm).toBeDisabled();
  fireEvent.change(dialog.getByRole("textbox", { name: /to confirm/ }), { target: { value: "pgbase-20261114-a1.tar.gz" } });
  fireEvent.click(confirm);
  await waitFor(() => expect(restore).toHaveBeenCalledWith(entry.id));
});

it("lets the user close the pane when the linked archive does not exist", async () => {
  const router = renderAt("?backup=missing");
  expect(await screen.findByText("Not found.")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Close" }));
  await waitFor(() => expect(router.state.location.search).toBe(""));
});

it("does not report a missing archive from a failed refresh and opens it when retry succeeds", async () => {
  const uploaded = { ...entry, id: "new-upload" };
  const { router } = renderActions();
  await screen.findByRole("cell", { name: entry.id });
  vi.mocked(backups.listBackups).mockRejectedValueOnce(new Error("offline")).mockResolvedValue([entry, uploaded]);
  fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
  await screen.findByText(/showing the last loaded data/);
  await act(async () => { await router.navigate(`/backups?backup=${uploaded.id}`); });
  expect(screen.queryByText("Not found.")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("heading", { name: uploaded.id })).toBeInTheDocument();
});

it.each(["unchanged", "selected", "closed"])("respects the archive selection while an upload finishes (%s)", async (choice) => {
  const uploaded = { ...entry, id: "new-upload" };
  let finish!: (value: backups.BackupEntry) => void;
  const upload = vi.spyOn(backups, "uploadBackup").mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
  const { router } = renderActions();
  const row = await screen.findByRole("cell", { name: entry.id });
  fireEvent.change(screen.getByLabelText("Upload archive"), { target: { files: [new File(["gz"], "late.tar.gz")] } });
  await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(screen.getByRole("button", { name: "Create backup" })).toBeDisabled());
  if (choice !== "unchanged") {
    fireEvent.click(row);
    expect(await screen.findByRole("button", { name: "Restore" })).toBeDisabled();
    if (choice === "closed") {
      fireEvent.click(screen.getByRole("button", { name: "Close" }));
      await waitFor(() => expect(screen.queryByRole("region", { name: "Backup" })).not.toBeInTheDocument());
    }
  }
  vi.mocked(backups.listBackups).mockResolvedValue([entry, uploaded]);
  finish(uploaded);
  await screen.findByRole("cell", { name: uploaded.id });
  await waitFor(() => expect(screen.getByRole("button", { name: "Create backup" })).toBeEnabled());
  if (choice === "closed") {
    expect(router.state.location.search).toBe("");
    expect(screen.queryByRole("region", { name: "Backup" })).not.toBeInTheDocument();
    return;
  }
  const selected = choice === "selected" ? entry.id : uploaded.id;
  expect(await screen.findByRole("heading", { name: selected })).toBeInTheDocument();
  expect(router.state.location.search).toBe(`?backup=${selected}`);
});

it.each(["Delete", "Restore"])("a late %s result leaves the newly opened archive selected", async (label) => {
  const other = { ...entry, id: "another-archive" };
  vi.mocked(backups.listBackups).mockResolvedValue([entry, other]);
  let finish!: (value: backups.BackupJob) => void;
  const pending = new Promise<backups.BackupJob>((resolve) => { finish = resolve; });
  const start = label === "Delete" ? vi.spyOn(backups, "deleteBackup").mockReturnValue(pending.then(() => undefined))
    : vi.spyOn(backups, "restoreBackup").mockReturnValue(pending);
  vi.spyOn(backups, "getBackupJob").mockResolvedValue(job);
  const { client, router } = renderActions(`?backup=${entry.id}`);
  fireEvent.click(await screen.findByRole("button", { name: label }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByRole("textbox"), { target: { value: `pgbase-${entry.id}.tar.gz` } });
  fireEvent.click(dialog.getByRole("button", { name: label }));
  await waitFor(() => expect(start).toHaveBeenCalledWith(entry.id));
  fireEvent.click(dialog.getByRole("button", { name: "Cancel" }));
  fireEvent.click(screen.getByRole("cell", { name: other.id }));
  await screen.findByRole("heading", { name: other.id });
  expect(screen.getByRole("button", { name: "Create backup" })).toBeDisabled();
  finish(job);
  await waitFor(() => expect(client.getMutationCache().getAll().at(-1)?.state.status).toBe("success"));
  if (label === "Restore") {
    expect(operations.findOperation("restore")?.id).toBe(job.id);
    expect(await screen.findByText("Validating the archive")).toBeInTheDocument();
  } else {
    await waitFor(() => expect(backups.listBackups).toHaveBeenCalledTimes(2));
  }
  expect(router.state.location.search).toBe(`?backup=${other.id}`);
  expect(screen.getByRole("heading", { name: other.id })).toBeInTheDocument();
});

it.each(["create", "restore"] as const)("keeps writes locked while recovering a lost %s response", async (operation) => {
  const started = { ...job, operation };
  const start = operation === "create" ? vi.spyOn(backups, "createBackup") : vi.spyOn(backups, "restoreBackup");
  start.mockRejectedValue(new Error("Response lost"));
  vi.spyOn(notifications, "toast").mockImplementation(() => {});
  vi.spyOn(backups, "getBackupJob").mockResolvedValue(started);
  // A read started before the POST cannot establish whether the server accepted it.
  let finishEarlier!: (jobs: backups.BackupJob[]) => void;
  const list = vi.mocked(backups.listRunningBackupJobs).mockReturnValueOnce(new Promise((resolve) => { finishEarlier = resolve; }));
  const { client } = renderActions(`?backup=${entry.id}`);
  await waitFor(() => expect(list).toHaveBeenCalledTimes(1));
  let discover!: (jobs: backups.BackupJob[]) => void;
  list.mockReturnValue(new Promise((resolve) => { discover = resolve; }));
  const create = screen.getByRole("button", { name: "Create backup" });
  let confirm = create;
  if (operation === "restore") {
    fireEvent.click(screen.getByRole("button", { name: "Restore" }));
    const dialog = within(screen.getByRole("dialog"));
    fireEvent.change(dialog.getByRole("textbox"), { target: { value: `pgbase-${entry.id}.tar.gz` } });
    confirm = dialog.getByRole("button", { name: "Restore" });
  }
  fireEvent.click(confirm);
  await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
  finishEarlier([]);
  await waitFor(() => expect(create).toBeDisabled());
  expect(client.isMutating()).toBe(1);
  expect(confirm).toBeDisabled();
  fireEvent.click(confirm);
  expect(start).toHaveBeenCalledTimes(1);
  discover([started]);
  await waitFor(() => expect(client.getMutationCache().getAll().at(-1)?.state.status).toBe("error"));
  await waitFor(() => expect(backups.getBackupJob).toHaveBeenCalled());
  expect(start).toHaveBeenCalledTimes(1);
  expect(create).toBeDisabled();
  expect(confirm).toBeDisabled();
});

it("keeps writes locked if the check after a lost response fails until refresh confirms no running jobs", async () => {
  vi.spyOn(backups, "createBackup").mockRejectedValue(new Error("Response lost"));
  vi.spyOn(notifications, "toast").mockImplementation(() => {});
  const { client } = renderActions();
  await waitFor(() => expect(client.getQueryData(runningBackupJobsQuery.queryKey)).toEqual([]));
  vi.mocked(backups.listRunningBackupJobs).mockRejectedValueOnce(new Error("Offline"));
  const create = screen.getByRole("button", { name: "Create backup" });
  fireEvent.click(create);
  await waitFor(() => expect(client.getMutationCache().getAll().at(-1)?.state.status).toBe("error"));
  expect(client.getQueryState(runningBackupJobsQuery.queryKey)?.status).toBe("error");
  await waitFor(() => expect(create).toBeDisabled());
  fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
  await waitFor(() => expect(create).toBeEnabled());
  expect(client.getQueryState(runningBackupJobsQuery.queryKey)?.status).toBe("success");
});

it("disables an already open confirmation when the server reports a running restore", async () => {
  let discover!: (value: backups.BackupJob[]) => void;
  vi.mocked(backups.listRunningBackupJobs).mockImplementation(() => new Promise((resolve) => { discover = resolve; }));
  vi.spyOn(backups, "getBackupJob").mockResolvedValue(job);
  const restore = vi.spyOn(backups, "restoreBackup").mockResolvedValue(job);
  renderActions(`?backup=${entry.id}`);
  fireEvent.click(await screen.findByRole("button", { name: "Restore" }));
  const dialog = within(screen.getByRole("dialog"));
  const text = dialog.getByRole("textbox");
  fireEvent.change(text, { target: { value: `pgbase-${entry.id}.tar.gz` } });
  expect(dialog.getByRole("button", { name: "Restore" })).toBeEnabled();
  discover([job]);
  await waitFor(() => expect(dialog.getByRole("button", { name: "Restore" })).toBeDisabled());
  fireEvent.keyDown(text, { key: "Enter" });
  expect(restore).not.toHaveBeenCalled();
});

it("discovers a running restore on refresh even while an old completed backup is linked", async () => {
  const old: backups.BackupJob = { ...job, id: "old", operation: "create", status: "completed", phase: "completed" };
  vi.spyOn(backups, "getBackupJob").mockImplementation(async (id) => id === old.id ? old : job);
  renderActions("?job=old");
  await screen.findByText("Completed");
  await waitFor(() => expect(backups.listRunningBackupJobs).toHaveBeenCalled());
  vi.mocked(backups.listRunningBackupJobs).mockResolvedValue([job]);
  fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
  expect(await screen.findByText("Validating the archive")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Create backup" })).toBeDisabled();
  expect(screen.getByLabelText("Upload archive")).toBeDisabled();
});

it("keeps writes locked after a dropped status request until retry confirms a failed restore", async () => {
  const read = vi.spyOn(backups, "getBackupJob").mockResolvedValue(job);
  const { client } = renderActions(`?job=${job.id}`);
  await screen.findByText("Validating the archive");
  const offline = new ApiError(503, "unavailable", "Server switching");
  read.mockRejectedValue(offline);
  // Simulate the final failed poll without waiting through all the automatic retries.
  await act(async () => {
    await expect(client.fetchQuery({ ...backupJobQuery(job.id), retry: false })).rejects.toBe(offline);
  });
  const retry = await screen.findByRole("button", { name: "Retry" });
  expect(screen.getByRole("region", { name: "Restore" })).toHaveAttribute("data-tone", "warning");
  expect(screen.getByRole("button", { name: "Create backup" })).toBeDisabled();
  read.mockResolvedValue({ ...job, status: "failed", phase: "interrupted", error: "The process stopped before completion." });
  fireEvent.click(retry);
  expect(await screen.findByText("Interrupted by a server stop")).toBeInTheDocument();
  expect(screen.getByText("The process stopped before completion.")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Create backup" })).toBeEnabled();
});

it.each(["server", "tracked"])("drops a vanished job without navigating away from the selected archive (%s)", async (source) => {
  const notify = vi.spyOn(notifications, "toast").mockImplementation(() => {});
  if (source === "server") vi.mocked(backups.listRunningBackupJobs).mockResolvedValueOnce([job]);
  else operations.trackOperation({ kind: "restore", id: job.id, subject: entry.id });
  vi.spyOn(backups, "getBackupJob").mockRejectedValue(new ApiError(404, "not_found", "Expired job"));
  const { client, router } = renderActions(`?backup=${entry.id}`);
  await waitFor(() => expect(notify).toHaveBeenCalledWith("That job is no longer known to the server.", "danger"));
  await waitFor(() => expect(screen.queryByText("Waiting for the server…")).not.toBeInTheDocument());
  await waitFor(() => expect(client.getQueryData(runningBackupJobsQuery.queryKey)).toEqual([]));
  expect(operations.findOperation("restore")).toBeUndefined();
  expect(router.state.location.search).toBe(`?backup=${entry.id}`);
  expect(screen.getByRole("button", { name: "Create backup" })).toBeEnabled();
  expect(notify).toHaveBeenCalledTimes(1);
});

it("reconnects to upload progress and cancellation after leaving the backups page", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([
    { path: "/backups", element: <><BackupsActions /><BackupsView /></> },
    { path: "/other", element: <p>Other page</p> },
  ], { initialEntries: ["/backups"] });
  const upload = vi.spyOn(backups, "uploadBackup").mockImplementation((_file, signal) =>
    new Promise((_resolve, reject) => signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
  const { container } = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  await screen.findByRole("cell", { name: entry.id });
  fireEvent.change(container.querySelector("input[type=file]")!, { target: { files: [new File(["gz"], "moving.tgz")] } });
  await screen.findByRole("button", { name: "Cancel" });
  const [, signal, report] = upload.mock.calls[0];
  await act(async () => { await router.navigate("/other"); });
  expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
  report!(0.5);
  await act(async () => { await router.navigate("/backups"); });
  await screen.findByText("50%");
  expect(screen.getByRole("button", { name: "Create backup" })).toBeDisabled();
  act(() => report!(0.75));
  await screen.findByText("75%");
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  expect(signal?.aborted).toBe(true);
  await waitFor(() => expect(screen.getByRole("button", { name: "Create backup" })).toBeEnabled());
  expect(upload).toHaveBeenCalledTimes(1);
});

it("re-reads the archive list after a cancelled upload, since the server may have stored it anyway", async () => {
  const list = vi.mocked(backups.listBackups);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([{ path: "*", element: <><BackupsActions /><BackupsView /></> }], { initialEntries: ["/backups"] });
  vi.spyOn(backups, "uploadBackup").mockImplementation((_file, signal) => new Promise((_resolve, reject) => signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
  const { container } = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  await screen.findByRole("cell", { name: entry.id });
  const reads = list.mock.calls.length;
  fireEvent.change(container.querySelector("input[type=file]")!, { target: { files: [new File(["gz"], "late.tar.gz")] } });
  fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(list.mock.calls.length).toBeGreaterThan(reads));
});

it("explains a server without the backup console, with Create and Upload disabled for that reason and no retries", async () => {
  const list = vi.spyOn(backups, "listBackups").mockRejectedValue(new ApiError(404, "not_found", "Not found"));
  // The app's own retry rule, with no delay so a retry would show within the test.
  const client = new QueryClient({ defaultOptions: { queries: { retry: appClient.getDefaultOptions().queries?.retry, retryDelay: 0 } } });
  const router = createMemoryRouter([{ path: "*", element: <><BackupsActions /><BackupsView /></> }], { initialEntries: ["/backups"] });
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
  expect(await screen.findByRole("heading", { name: "The backup console is off" })).toBeInTheDocument();
  expect(screen.getByText(/PGBASE_BACKUPS_DIRECTORY/)).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  for (const control of [screen.getByRole("button", { name: "Create backup" }), screen.getByLabelText("Upload archive")]) {
    expect(control).toBeDisabled();
    expect(control).toHaveAccessibleDescription(/backup directory/);
  }
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(list).toHaveBeenCalledTimes(1);
  expect(backups.listRunningBackupJobs).not.toHaveBeenCalled();
  expect(storage.getBackupStorageSettings).not.toHaveBeenCalled();
});

it("keeps the generic error and its retry for other list failures", async () => {
  vi.spyOn(backups, "listBackups").mockRejectedValue(new ApiError(500, "internal", "boom"));
  renderAt("");
  expect(await screen.findByRole("button", { name: "Retry" })).toBeInTheDocument();
  expect(screen.queryByRole("heading", { name: "The backup console is off" })).not.toBeInTheDocument();
});
