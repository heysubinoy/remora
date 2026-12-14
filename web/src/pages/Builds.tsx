import { useMemo } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { GitCommitHorizontal } from "lucide-react";
import { api, type Build } from "../lib/api";
import { shortSha, triggerLabel } from "../lib/format";
import { Ago, Elapsed, Empty, ErrorNotice, JobStrip, SkeletonRows, StatusIcon, statusWord } from "../components/ui";

const FILTERS = [
  { value: "", label: "All" },
  { value: "active", label: "Active" },
  { value: "failed", label: "Failed" },
] as const;

export function Builds() {
  const [params, setParams] = useSearchParams();
  const status = params.get("status") ?? "";
  const pipeline = params.get("pipeline") ?? "";

  const pipelines = useQuery({ queryKey: ["pipelines"], queryFn: api.pipelines });
  const builds = useInfiniteQuery({
    queryKey: ["builds", { status, pipeline }],
    queryFn: ({ pageParam }) => api.builds({ status, pipeline, limit: 40, before: pageParam }),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => last.next,
  });
  const rows = useMemo(() => builds.data?.pages.flatMap((p) => p.builds) ?? [], [builds.data]);

  const set = (k: string, v: string) => {
    const next = new URLSearchParams(params);
    if (v) next.set(k, v);
    else next.delete(k);
    setParams(next, { replace: true });
  };

  const noPipelines = pipelines.data && pipelines.data.pipelines.length === 0;

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1>Builds</h1>
        </div>
        <div className="page-actions">
          <div className="seg" role="group" aria-label="Filter by status">
            {FILTERS.map((f) => (
              <button key={f.value} aria-pressed={status === f.value} onClick={() => set("status", f.value)}>
                {f.label}
              </button>
            ))}
          </div>
          <select className="select" style={{ width: 180 }} value={pipeline} onChange={(e) => set("pipeline", e.target.value)} aria-label="Filter by pipeline">
            <option value="">All pipelines</option>
            {pipelines.data?.pipelines.map((p) => (
              <option key={p.id} value={p.slug}>
                {p.name}
              </option>
            ))}
          </select>
        </div>
      </header>

      {builds.error && <ErrorNotice error={builds.error} onRetry={() => builds.refetch()} />}

      {!builds.error && !builds.isPending && rows.length === 0 ? (
        noPipelines ? (
          <Empty title="Nothing has been built yet" action={<Link className="btn btn-primary" to="/pipelines/new">Connect a repository</Link>}>
            A pipeline is a <code>remora.yml</code> in a Git repository. Connect one and its builds appear here as they run.
          </Empty>
        ) : (
          <Empty title={status || pipeline ? "No builds match these filters" : "No builds yet"} action={status || pipeline ? <button className="btn btn-secondary" onClick={() => setParams({})}>Clear filters</button> : <Link className="btn btn-secondary" to="/pipelines">Run a pipeline</Link>}>
            {status || pipeline ? "Try another status or pipeline." : "Start one from the pipelines page, or push a commit to a pipeline that builds on push."}
          </Empty>
        )
      ) : (
        <table className="table builds-table">
          <thead>
            <tr>
              <th style={{ width: 28 }}>
                <span className="sr-only">Status</span>
              </th>
              <th>Build</th>
              <th>Commit</th>
              <th>Jobs</th>
              <th className="num">Duration</th>
              <th className="num">Started</th>
            </tr>
          </thead>
          <tbody>{builds.isPending ? <SkeletonRows cols={[60, 50, 80, 40, 50, 50]} /> : rows.map((b) => <BuildRow key={b.id} b={b} />)}</tbody>
        </table>
      )}
      {builds.hasNextPage && (
        <div className="load-more">
          <button className="btn btn-secondary" onClick={() => builds.fetchNextPage()} disabled={builds.isFetchingNextPage}>
            {builds.isFetchingNextPage ? "Loading…" : "Show older builds"}
          </button>
        </div>
      )}
    </div>
  );
}

export function BuildRow({ b, showPipeline = true }: { b: Build; showPipeline?: boolean }) {
  const nav = useNavigate();
  const go = () => nav(`/builds/${b.id}`);
  return (
    <tr className="clickable" onClick={go}>
      <td>
        <StatusIcon status={b.status} />
      </td>
      <td className="nowrap">
        <Link to={`/builds/${b.id}`} onClick={(e) => e.stopPropagation()} className="build-id" aria-label={`${b.pipeline} build ${b.number}, ${statusWord(b.status)}`}>
          {showPipeline && <span className="build-pipeline">{b.pipeline}</span>}
          <span className="mono tnum">#{b.number}</span>
        </Link>
      </td>
      <td className="commit-cell">
        <div className="truncate commit-msg">{b.error && b.jobs.length === 0 ? <span className="st-failed">{b.error}</span> : b.message || "—"}</div>
        <div className="commit-meta faint">
          <GitCommitHorizontal size={13} aria-hidden />
          <span className="mono">{shortSha(b.sha)}</span>
          {b.pr ? (
            <span className="mono nowrap">
              PR #{b.pr} · {b.branch} → {b.baseBranch}
            </span>
          ) : (
            <span className="mono">{b.branch}</span>
          )}
          <span className="truncate">{triggerLabel(b.trigger, b.actor)}</span>
        </div>
      </td>
      <td>
        <JobStrip jobs={b.jobs} />
      </td>
      <td className="num muted">
        <Elapsed start={b.startedAt} end={b.finishedAt} />
      </td>
      <td className="num muted">
        <Ago iso={b.createdAt} />
      </td>
    </tr>
  );
}
