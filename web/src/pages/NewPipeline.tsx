import { useState, type FormEvent } from "react";
import { Link, useNavigate } from "react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft } from "lucide-react";
import { api, ApiError, type Pipeline } from "../lib/api";
import { ErrorNotice, FieldError } from "../components/ui";

export function NewPipeline() {
  const nav = useNavigate();
  const qc = useQueryClient();
  const [form, setForm] = useState({ name: "", repoUrl: "", branch: "main", path: "remora.yml", repoToken: "" });
  const create = useMutation({
    mutationFn: () => api.post<Pipeline>("/api/v1/pipelines", { ...form, repoToken: form.repoToken || undefined }),
    onSuccess: (p) => {
      qc.invalidateQueries({ queryKey: ["pipelines"] });
      nav(`/pipelines/${p.slug}/editor`);
    },
  });
  const fields = create.error instanceof ApiError ? create.error.fields : {};
  const set = (k: keyof typeof form) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [k]: e.target.value }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    create.mutate();
  };

  return (
    <div className="page narrow">
      <Link to="/pipelines" className="back faint">
        <ArrowLeft size={14} /> Pipelines
      </Link>
      <header className="page-head">
        <div>
          <h1>Connect a repository</h1>
          <p>Remora reads <code>remora.yml</code> from the branch you choose and commits your edits back to it.</p>
        </div>
      </header>
      <form className="form" onSubmit={submit} noValidate>
        <div className="field">
          <label htmlFor="name">Name</label>
          <input id="name" className="input" value={form.name} onChange={set("name")} placeholder="Storefront API" aria-invalid={!!fields.name || !!fields.slug} autoFocus />
          <FieldError msg={fields.name || fields.slug} />
        </div>
        <div className="field">
          <label htmlFor="repo">Repository URL</label>
          <input id="repo" className="input mono" value={form.repoUrl} onChange={set("repoUrl")} placeholder="https://github.com/acme/storefront.git" aria-invalid={!!fields.repoUrl} spellCheck={false} />
          <span className="hint">HTTPS, SSH (git@host:org/repo.git), or a path on the server.</span>
          <FieldError msg={fields.repoUrl} />
        </div>
        <div className="form-row">
          <div className="field">
            <label htmlFor="branch">Branch</label>
            <input id="branch" className="input mono" value={form.branch} onChange={set("branch")} aria-invalid={!!fields.branch} spellCheck={false} />
            <FieldError msg={fields.branch} />
          </div>
          <div className="field">
            <label htmlFor="path">Pipeline file</label>
            <input id="path" className="input mono" value={form.path} onChange={set("path")} aria-invalid={!!fields.path} spellCheck={false} />
            <FieldError msg={fields.path} />
          </div>
        </div>
        <div className="field">
          <label htmlFor="token">Access token <span className="faint">(optional)</span></label>
          <input id="token" className="input mono" type="password" value={form.repoToken} onChange={set("repoToken")} placeholder="For private HTTPS repos" autoComplete="off" />
          <span className="hint">Needs read access to build and write access to commit edits. Stored encrypted; machines never see it.</span>
        </div>
        {create.error && !Object.keys(fields).length && <ErrorNotice error={create.error} />}
        <div className="form-actions">
          <button className="btn btn-primary" type="submit" disabled={create.isPending || !form.name || !form.repoUrl}>
            {create.isPending ? "Checking repository…" : "Connect repository"}
          </button>
          <Link to="/pipelines" className="btn btn-ghost">
            Cancel
          </Link>
        </div>
      </form>
    </div>
  );
}
