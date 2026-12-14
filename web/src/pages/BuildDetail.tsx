import { useEffect, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, Ban, GitCommitHorizontal, Hand, RotateCcw, Server } from "lucide-react";
import { api, type Build, type Job } from "../lib/api";
import { duration, shortSha, triggerLabel } from "../lib/format";
import { Ago, Elapsed, ErrorNotice, Status, StatusIcon } from "../components/ui";
import { JobGraph } from "../components/JobGraph";
import { LogView } from "../components/LogView";
import { useCan } from "../components/Shell";

/** Pick the job to show: the URL's, else the first failed, running, or last job. */
function defaultJob(b: Build): Job | undefined {
  return b.jobs.find((j) => j.status === "failed") ?? b.jobs.find((j) => j.status === "running") ?? b.jobs.find((j) => j.status === "blocked") ?? [...b.jobs].reverse().find((j) => j.startedAt) ?? b.jobs[0];
}

export function BuildDetail() {
  const { id = "" } = useParams();
  const [params, setParams] = useSearchParams();
  const nav = useNavigate();
  const qc = useQueryClient();
  const can = useCan();
  const q = useQuery({ queryKey: ["build", id], queryFn: () => api.build(id), refetchInterval: (query) => (query.state.data && ["success", "failed", "cancelled"].includes(query.state.data.status) ? false : 10000) });

  const cancel = useMutation({ mutationFn: () => api.post(`/api/v1/builds/${id}/cancel`), onSuccess: () => qc.invalidateQueries({ queryKey: ["build", id] }) });
  const retry = useMutation({ mutationFn: () => api.post<Build>(`/api/v1/builds/${id}/retry`), onSuccess: (b) => nav(`/builds/${b.id}`) });
  const approve = useMutation({ mutationFn: (jobId: string) => api.post(`/api/v1/jobs/${jobId}/approve`), onSuccess: () => qc.invalidateQueries({ queryKey: ["build", id] }) });

  const b = q.data;
  const jobKey = params.get("job");
  const job = b ? (b.jobs.find((j) => j.key === jobKey) ?? defaultJob(b)) : undefined;
  const [hovered, setHovered] = useState<string | null>(null);

  useEffect(() => {
    if (b) document.title = `${b.status === "failed" ? "✕ " : b.status === "success" ? "✓ " : ""}${b.pipeline} #${b.number} · Remora`;
    return () => {
      document.title = "Remora";
    };
  }, [b]);

  if (q.error) return <div className="page"><ErrorNotice error={q.error} onRetry={() => q.refetch()} /></div>;
  if (!b)
    return (
      <div className="page-wide" aria-busy>
        <span className="skel" style={{ width: 240, height: 26, marginBottom: 16 }} />
        <span className="skel" style={{ width: "60%", height: 14 }} />
      </div>
    );

  const active = !["success", "failed", "cancelled"].includes(b.status);
  const selectJob = (key: string | null) => {
    if (!key) return;
    const next = new URLSearchParams(params);
    next.set("job", key);
    setParams(next, { replace: true });
  };
  const errors = [cancel.error, retry.error, approve.error].filter(Boolean);

  return (
    <div className="build">
      <header className="build-head">
        <Link to={`/pipelines/${b.pipeline}`} className="back faint">
          <ArrowLeft size={14} /> {b.pipeline}
        </Link>
        <div className="build-title">
          <div className="build-title-main">
            <h1>
              <span className="mono tnum">#{b.number}</span> <span className="build-msg">{b.message || "Build"}</span>
            </h1>
            <div className="build-meta">
              <Status status={b.status} />
              <span className="sep" aria-hidden />
              <span className="nowrap">
                <GitCommitHorizontal size={14} aria-hidden /> <span className="mono">{shortSha(b.sha)}</span> on <span className="mono">{b.branch}</span>
                {b.pr ? (
                  <>
                    {" "}
                    · pull request <span className="mono">#{b.pr}</span> into <span className="mono">{b.baseBranch}</span>
                  </>
                ) : null}
              </span>
              <span className="sep" aria-hidden />
              <span>{triggerLabel(b.trigger, b.actor)}</span>
              <span className="sep" aria-hidden />
              <Ago iso={b.createdAt} />
              {b.startedAt && (
                <>
                  <span className="sep" aria-hidden />
                  <span>
                    {b.finishedAt ? "took" : b.status === "blocked" ? "waiting for" : "running for"} <Elapsed start={b.startedAt} end={b.finishedAt} />
                  </span>
                </>
              )}
            </div>
          </div>
          <div className="page-actions">
            {active && (
              <button className="btn btn-danger" onClick={() => cancel.mutate()} disabled={!can("write") || cancel.isPending} title={can("write") ? undefined : "Your token is read-only"}>
                <Ban /> {cancel.isPending ? "Cancelling…" : "Cancel build"}
              </button>
            )}
            <button className={active ? "btn btn-secondary" : "btn btn-primary"} onClick={() => retry.mutate()} disabled={!can("write") || retry.isPending} title={can("write") ? "Run again from the same commit" : "Your token is read-only"}>
              <RotateCcw /> {retry.isPending ? "Starting…" : "Rebuild"}
            </button>
          </div>
        </div>
        {errors.map((e, i) => (
          <ErrorNotice key={i} error={e} />
        ))}
        {b.untrusted && (
          <div className="notice warn">
            <Hand />
            <div>
              This build runs code from a fork. Its first jobs wait until someone approves them, and no job receives secrets.
            </div>
          </div>
        )}
        {b.error && b.jobs.length === 0 && (
          <div className="notice error build-error">
            <div>
              <strong>{b.error.startsWith("secrets not set") ? "A secret this pipeline needs isn't set." : "The pipeline file couldn't be used."}</strong>
              <pre className="mono">{b.error}</pre>
              <Link className="link" to={b.error.startsWith("secrets not set") ? `/pipelines/${b.pipeline}/settings` : `/pipelines/${b.pipeline}/editor`}>
                {b.error.startsWith("secrets not set") ? "Add it in the pipeline's settings" : "Open the editor to fix it"}
              </Link>
            </div>
          </div>
        )}
      </header>

      {b.jobs.length > 0 && (
        <>
          <div className="build-graph" aria-label="Job graph">
            <JobGraph
              compact
              jobs={b.jobs.map((j) => ({ key: j.key, name: j.name, needs: j.needs, status: j.status, approval: j.approval, if: j.if, machine: j.machineName, duration: j.startedAt ? duration(j.startedAt, j.finishedAt) : undefined }))}
              selected={job?.key}
              hovered={hovered}
              onHover={setHovered}
              onSelect={selectJob}
            />
          </div>

          <div className="build-body">
            <aside className="jobs-list" aria-label="Jobs">
              {b.jobs.map((j) => (
                <button key={j.id} className={`job-item ${job?.id === j.id ? "current" : ""}`} onClick={() => selectJob(j.key)} onMouseEnter={() => setHovered(j.key)} onMouseLeave={() => setHovered(null)} aria-current={job?.id === j.id}>
                  <StatusIcon status={j.status} />
                  <span className="truncate job-item-name">{j.name}</span>
                  <span className="mono faint tnum">{j.startedAt ? duration(j.startedAt, j.finishedAt) : ""}</span>
                </button>
              ))}
            </aside>
            {job && (
              <section className="job-pane" aria-label={`Job ${job.name}`}>
                <div className="job-pane-head">
                  <div>
                    <h2>{job.name}</h2>
                    <div className="job-facts">
                      <Status status={job.status} />
                      {job.machineName && (
                        <span className="nowrap">
                          <Server size={13} aria-hidden /> <span className="mono">{job.machineName}</span>
                        </span>
                      )}
                      {job.runsOn.length > 0 && <span className="mono faint">runs-on {job.runsOn.join(" + ")}</span>}
                      {job.image && <span className="mono faint">image {job.image}</span>}
                      {job.approvedBy && <span className="faint">approved by {job.approvedBy}</span>}
                    </div>
                  </div>
                  {job.status === "blocked" && (
                    <button className="btn btn-primary" onClick={() => approve.mutate(job.id)} disabled={!can("write") || approve.isPending}>
                      <Hand /> {approve.isPending ? "Approving…" : `Approve ${job.name}`}
                    </button>
                  )}
                </div>
                {job.error && job.status !== "skipped" && job.status !== "cancelled" && (
                  <div className="notice error job-error" role="status">
                    <span>{job.error}</span>
                  </div>
                )}
                <LogView job={job} />
              </section>
            )}
          </div>
        </>
      )}
    </div>
  );
}
