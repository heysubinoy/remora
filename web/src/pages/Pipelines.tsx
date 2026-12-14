import { Link, useNavigate } from "react-router";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Play, Plus } from "lucide-react";
import { api, type Build, type PipelineSummary } from "../lib/api";
import { prettyRepo } from "../lib/format";
import { Ago, Empty, ErrorNotice, SkeletonRows, StatusIcon, statusWord } from "../components/ui";
import { useCan } from "../components/Shell";

export function Pipelines() {
  const q = useQuery({ queryKey: ["pipelines"], queryFn: api.pipelines });
  const can = useCan();
  const list = q.data?.pipelines ?? [];
  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1>Pipelines</h1>
          <p>Each pipeline is a <code>remora.yml</code> on a branch of a Git repository.</p>
        </div>
        {can("admin") && list.length > 0 && (
          <Link to="/pipelines/new" className="btn btn-primary">
            <Plus /> New pipeline
          </Link>
        )}
      </header>
      {q.error && <ErrorNotice error={q.error} onRetry={() => q.refetch()} />}
      {!q.isPending && !q.error && list.length === 0 ? (
        <Empty title="Connect your first repository" action={can("admin") ? <Link to="/pipelines/new" className="btn btn-primary"><Plus /> New pipeline</Link> : undefined}>
          Point Remora at a Git repository. If it has no <code>remora.yml</code> yet, you can draw the pipeline in the editor and Remora commits the file for you.
        </Empty>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>Pipeline</th>
              <th>Last 20 builds</th>
              <th>Last build</th>
              <th className="num">
                <span className="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>{q.isPending ? <SkeletonRows rows={3} cols={[50, 60, 40, 20]} /> : list.map((p) => <PipelineRow key={p.id} p={p} canRun={can("write")} />)}</tbody>
        </table>
      )}
    </div>
  );
}

function PipelineRow({ p, canRun }: { p: PipelineSummary; canRun: boolean }) {
  const nav = useNavigate();
  const run = useMutation({ mutationFn: () => api.trigger(p.id), onSuccess: (b: Build) => nav(`/builds/${b.id}`) });
  return (
    <tr className="clickable" onClick={() => nav(`/pipelines/${p.slug}`)}>
      <td>
        <Link to={`/pipelines/${p.slug}`} onClick={(e) => e.stopPropagation()} className="pl-name">
          {p.name}
        </Link>
        <div className="faint mono pl-repo truncate">
          {prettyRepo(p.repoUrl)} · {p.branch} · {p.path}
        </div>
      </td>
      <td>
        <History items={p.history} />
      </td>
      <td>
        {p.lastBuild ? (
          <span className="nowrap pl-last">
            <StatusIcon status={p.lastBuild.status} />
            <span className="mono tnum">#{p.lastBuild.number}</span>
            <span className="faint">
              <Ago iso={p.lastBuild.createdAt} />
            </span>
          </span>
        ) : (
          <span className="faint">Never built</span>
        )}
      </td>
      <td className="num">
        <button
          className="btn btn-secondary btn-sm"
          disabled={!canRun || run.isPending}
          title={canRun ? `Build ${p.branch} now` : "Your token is read-only"}
          onClick={(e) => {
            e.stopPropagation();
            run.mutate();
          }}
        >
          <Play /> {run.isPending ? "Starting…" : "Run"}
        </button>
        {run.error && <div className="error">{run.error.message}</div>}
      </td>
    </tr>
  );
}

/** Oldest → newest, one tick per build: the pipeline's recent health at a glance. */
function History({ items }: { items: PipelineSummary["history"] }) {
  if (!items.length) return <span className="faint">—</span>;
  return (
    <span className="history" aria-label={`Recent builds: ${items.map((i) => `#${i.number} ${statusWord(i.status)}`).join(", ")}`}>
      {items.map((i) => (
        <Link key={i.id} to={`/builds/${i.id}`} className={`tick tk-${i.status}`} title={`#${i.number} — ${statusWord(i.status)}`} onClick={(e) => e.stopPropagation()} />
      ))}
    </span>
  );
}
