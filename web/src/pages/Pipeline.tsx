import { useEffect, useMemo, useState, type FormEvent } from "react";
import { Link, NavLink, Outlet, useNavigate, useOutletContext, useParams } from "react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, Play } from "lucide-react";
import { api, ApiError, type Build, type Pipeline } from "../lib/api";
import { prettyRepo } from "../lib/format";
import { Empty, ErrorNotice, FieldError, SkeletonRows } from "../components/ui";
import { BuildRow } from "./Builds";
import { useCan } from "../components/Shell";
import { PipelineConnect } from "./PipelineConnect";
import { PipelineSecrets } from "./PipelineSecrets";

export interface PipelineCtx {
  pipeline: Pipeline;
}

export function usePipeline() {
  return useOutletContext<PipelineCtx>().pipeline;
}

export function PipelineLayout() {
  const { slug = "" } = useParams();
  const nav = useNavigate();
  const can = useCan();
  const q = useQuery({ queryKey: ["pipeline", slug], queryFn: () => api.pipeline(slug) });
  const run = useMutation({ mutationFn: () => api.trigger(slug), onSuccess: (b: Build) => nav(`/builds/${b.id}`) });

  useEffect(() => {
    if (q.data) document.title = `${q.data.name} · Remora`;
  }, [q.data]);

  if (q.error) return <div className="page"><ErrorNotice error={q.error} onRetry={() => q.refetch()} /></div>;
  const p = q.data;
  return (
    <div className="pipeline">
      <header className="pipeline-head">
        <Link to="/pipelines" className="back faint">
          <ArrowLeft size={14} /> Pipelines
        </Link>
        <div className="page-head" style={{ marginBottom: 0 }}>
          <div>
            <h1>{p?.name ?? <span className="skel" style={{ width: 200, height: 26 }} />}</h1>
            {p && (
              <p className="mono pl-repo">
                {prettyRepo(p.repoUrl)} · {p.branch} · {p.path}
              </p>
            )}
          </div>
          <div className="page-actions">
            <button className="btn btn-secondary" onClick={() => run.mutate()} disabled={!p || !can("write") || run.isPending} title={can("write") ? undefined : "Your token is read-only"}>
              <Play /> {run.isPending ? "Starting…" : `Build ${p?.branch ?? ""}`}
            </button>
          </div>
        </div>
        {run.error && <ErrorNotice error={run.error} />}
        <nav className="tabs" aria-label="Pipeline">
          <NavLink to="" end>Builds</NavLink>
          <NavLink to="editor">Editor</NavLink>
          <NavLink to="settings">Settings</NavLink>
        </nav>
      </header>
      {p && <Outlet context={{ pipeline: p } satisfies PipelineCtx} />}
    </div>
  );
}

export function PipelineBuilds() {
  const p = usePipeline();
  const q = useInfiniteQuery({
    queryKey: ["builds", { pipeline: p.slug }],
    queryFn: ({ pageParam }) => api.builds({ pipeline: p.slug, limit: 40, before: pageParam }),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (l) => l.next,
  });
  const rows = useMemo(() => q.data?.pages.flatMap((x) => x.builds) ?? [], [q.data]);
  return (
    <div className="pipeline-section">
      {q.error && <ErrorNotice error={q.error} onRetry={() => q.refetch()} />}
      {!q.isPending && rows.length === 0 ? (
        <Empty title="No builds yet" action={<Link className="btn btn-secondary" to="editor">Open the editor</Link>}>
          Start a build with the button above, or push to <code>{p.branch}</code> if the pipeline builds on push.
        </Empty>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th style={{ width: 28 }}><span className="sr-only">Status</span></th>
              <th>Build</th>
              <th>Commit</th>
              <th>Jobs</th>
              <th className="num">Duration</th>
              <th className="num">Started</th>
            </tr>
          </thead>
          <tbody>{q.isPending ? <SkeletonRows cols={[60, 30, 80, 40, 50, 50]} /> : rows.map((b) => <BuildRow key={b.id} b={b} showPipeline={false} />)}</tbody>
        </table>
      )}
      {q.hasNextPage && (
        <div className="load-more">
          <button className="btn btn-secondary" onClick={() => q.fetchNextPage()} disabled={q.isFetchingNextPage}>
            Show older builds
          </button>
        </div>
      )}
    </div>
  );
}

export function PipelineSettings() {
  const p = usePipeline();
  const can = useCan();
  const qc = useQueryClient();
  const nav = useNavigate();
  const [form, setForm] = useState({ name: p.name, repoUrl: p.repoUrl, branch: p.branch, path: p.path, repoToken: "" });
  const [clearToken, setClearToken] = useState(false);
  const save = useMutation({
    mutationFn: () => api.patch<Pipeline>(`/api/v1/pipelines/${p.id}`, { ...form, repoToken: clearToken ? "" : form.repoToken || undefined }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["pipeline", p.slug] });
      qc.invalidateQueries({ queryKey: ["pipelines"] });
      setForm((f) => ({ ...f, repoToken: "" }));
      setClearToken(false);
    },
  });
  const [confirm, setConfirm] = useState("");
  const del = useMutation({
    mutationFn: () => api.del(`/api/v1/pipelines/${p.id}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["pipelines"] });
      nav("/pipelines");
    },
  });
  const fields = save.error instanceof ApiError ? save.error.fields : {};
  const set = (k: keyof typeof form) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [k]: e.target.value }));
  const readOnly = !can("admin");
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };

  return (
    <div className="pipeline-section narrow">
      {readOnly && <div className="notice">Only admin tokens can change pipeline settings.</div>}
      <form className="form" onSubmit={submit}>
        <fieldset disabled={readOnly}>
          <div className="field">
            <label htmlFor="ps-name">Name</label>
            <input id="ps-name" className="input" value={form.name} onChange={set("name")} aria-invalid={!!fields.name} />
            <FieldError msg={fields.name} />
          </div>
          <div className="field">
            <label htmlFor="ps-repo">Repository URL</label>
            <input id="ps-repo" className="input mono" value={form.repoUrl} onChange={set("repoUrl")} aria-invalid={!!fields.repoUrl} />
            <FieldError msg={fields.repoUrl} />
          </div>
          <div className="form-row">
            <div className="field">
              <label htmlFor="ps-branch">Branch</label>
              <input id="ps-branch" className="input mono" value={form.branch} onChange={set("branch")} aria-invalid={!!fields.branch} />
              <FieldError msg={fields.branch} />
            </div>
            <div className="field">
              <label htmlFor="ps-path">Pipeline file</label>
              <input id="ps-path" className="input mono" value={form.path} onChange={set("path")} aria-invalid={!!fields.path} />
              <FieldError msg={fields.path} />
            </div>
          </div>
          <div className="field">
            <label htmlFor="ps-token">Access token</label>
            <input id="ps-token" className="input mono" type="password" value={form.repoToken} onChange={set("repoToken")} placeholder={p.hasRepoToken ? "•••••••• (stored — type to replace)" : "None"} autoComplete="off" disabled={clearToken} />
            {p.hasRepoToken && (
              <label className="check">
                <input type="checkbox" checked={clearToken} onChange={(e) => setClearToken(e.target.checked)} /> Remove the stored token
              </label>
            )}
          </div>
          {save.error && !Object.keys(fields).length && <ErrorNotice error={save.error} />}
          <div className="form-actions">
            <button className="btn btn-primary" disabled={save.isPending}>
              {save.isPending ? "Saving…" : save.isSuccess ? "Saved" : "Save changes"}
            </button>
          </div>
        </fieldset>
      </form>

      <PipelineSecrets p={p} canEdit={!readOnly} />
      {!readOnly && <PipelineConnect p={p} />}

      {!readOnly && (
        <section className="danger-zone">
          <h3>Delete pipeline</h3>
          <p className="muted">Deletes its build history and logs from Remora. The repository and its <code>{p.path}</code> are not touched.</p>
          <div className="form-row form-row-end">
            <div className="field">
              <label htmlFor="confirm">Type <span className="mono">{p.slug}</span> to confirm</label>
              <input id="confirm" className="input mono" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
            </div>
            <button className="btn btn-danger" disabled={confirm !== p.slug || del.isPending} onClick={() => del.mutate()}>
              {del.isPending ? "Deleting…" : "Delete pipeline"}
            </button>
          </div>
          {del.error && <ErrorNotice error={del.error} />}
        </section>
      )}
    </div>
  );
}
