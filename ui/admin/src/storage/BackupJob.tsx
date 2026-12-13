import { useEffect, useRef } from "react";
import { useIsMutating, useQuery, useQueryClient } from "@tanstack/react-query";
import { RiCloseLine, RiRefreshLine } from "@remixicon/react";
import { isNotFound } from "../api/http";
import { operations, untrackOperation, useOperations } from "../app/operations";
import { errorText } from "../app/queries";
import { IconButton } from "../components/Button";
import { JobProgress } from "../components/JobProgress";
import { toast } from "../components/Toast";
import { useT } from "../i18n";
import { useTimeFormat } from "../app/format";
import { useSearchState } from "../app/search";
import { describePhase } from "./model";
import { backupJobQuery, backupsQuery, runningBackupJobsQuery } from "./queries";

export const backupWriteKey = ["backups", "write"] as const;

/** The server serializes all four writes, including uploads and deletes which never receive a job id. */
export function useBackupJob(listed: boolean) {
  const { params } = useSearchState();
  const tracked = useOperations().find((item) => item.kind === "backup" || item.kind === "restore");
  const running = useQuery({ ...runningBackupJobsQuery, enabled: listed });
  const pending = useIsMutating({ mutationKey: backupWriteKey });
  const active = tracked?.id ?? running.data?.[0]?.id ?? null;
  const linked = params.get("job") || null;
  // A previous result in the URL must not hide a newer operation discovered on the server.
  const linkedJob = useQuery({ ...backupJobQuery(linked ?? ""), enabled: linked !== null });
  const finished = linkedJob.data && linkedJob.data.status !== "running" && !isNotFound(linkedJob.error);
  const id = finished ? active ?? linked : linked ?? active;
  const otherJob = useQuery({ ...backupJobQuery(id ?? ""), enabled: id !== null && id !== linked });
  const job = id === linked ? linkedJob : otherJob;
  // A dropped connection during a restore is not a terminal status.
  const waiting = id !== null && !isNotFound(job.error) && (!job.data || job.data.status === "running");
  // A failed check cannot confirm that a start request with a lost response did nothing.
  const unverified = running.isError || (running.isPending && running.errorUpdatedAt > 0);
  return { id, busy: pending > 0 || waiting || unverified };
}

/** A backup job followed to completion; its id (URL or tracked) lets a reload re-attach. The navigation reports the outcome. */
export function BackupJobStrip({ id }: { id: string }) {
  const t = useT();
  const time = useTimeFormat();
  const queryClient = useQueryClient();
  const { params, update } = useSearchState();
  const job = useQuery(backupJobQuery(id));
  const status = job.data?.status;
  const notFound = isNotFound(job.error);
  const linked = params.get("job") === id;
  const settled = useRef(status !== "running" && status !== undefined);
  const gone = useRef(false);

  useEffect(() => {
    if (!notFound || gone.current) return;
    gone.current = true;
    // Clearing the URL alone would select the same missing job again from either fallback.
    if (operations().some((item) => item.id === id && (item.kind === "backup" || item.kind === "restore"))) untrackOperation(id);
    queryClient.setQueryData(runningBackupJobsQuery.queryKey, (jobs) => {
      if (jobs?.some((item) => item.id === id)) return jobs.filter((item) => item.id !== id);
      return undefined;
    });
    toast(t("storage.job.gone"), "danger");
    if (linked) update({ job: null }, { replace: true });
    void queryClient.invalidateQueries({ queryKey: backupsQuery.queryKey });
  }, [notFound, id, linked, queryClient, t, update]);

  useEffect(() => {
    if (!job.data || job.data.status === "running" || settled.current) return;
    settled.current = true;
    void queryClient.invalidateQueries({ queryKey: backupsQuery.queryKey });
    void queryClient.invalidateQueries({ queryKey: runningBackupJobsQuery.queryKey });
  }, [job.data, queryClient]);

  const data = job.data;
  const phase = data ? describePhase(data.phase) : undefined;
  const title = data ? t(data.operation === "restore" ? "storage.job.restore" : "storage.job.create") : t("storage.job.running");
  const state = status === "failed" ? "failed" : status === "completed" ? "done" : job.isError ? "attention" : "running";
  return (
    <div className="storage-job">
      <JobProgress
        title={title}
        state={state}
        detail={phase ? (phase.key ? t(phase.key, phase.vars) : phase.raw) : t("storage.job.waiting")}
        meta={data && `${data.backupId} · ${time(data.updatedAt)}`}
        done={phase?.vars?.done}
        total={phase?.vars?.total}
        error={data?.error ?? (job.error ? errorText(t, job.error) : undefined)}
        action={job.error ? <IconButton label={t("common.retry")} icon={RiRefreshLine} onClick={() => void job.refetch()} /> : data && status !== "running" && linked && <IconButton label={t("storage.job.dismiss")} icon={RiCloseLine} onClick={() => update({ job: null })} />}
      />
    </div>
  );
}
