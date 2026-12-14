import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { api, ApiError, type APIToken, type Scope } from "../lib/api";
import { Ago, CopyField, ErrorNotice, FieldError, SkeletonRows } from "../components/ui";
import { useCan, useMe } from "../components/Shell";

const SCOPES: { value: Scope; label: string; what: string }[] = [
  { value: "read", label: "Read", what: "See builds, logs, pipelines and machines. The safe default for AI agents." },
  { value: "write", label: "Write", what: "Also trigger, cancel and retry builds, approve jobs, and commit pipeline changes." },
  { value: "admin", label: "Admin", what: "Everything, including machines, pipelines' repositories and tokens." },
];

export function Settings() {
  const can = useCan();
  return (
    <div className="page narrow-wide">
      <header className="page-head">
        <div>
          <h1>Settings</h1>
        </div>
      </header>
      <McpSetup />
      {can("admin") ? <Tokens /> : <div className="notice">Only admin tokens can manage API tokens.</div>}
    </div>
  );
}

function McpSetup() {
  const origin = window.location.origin;
  const [client, setClient] = useState<"claude" | "json">("claude");
  return (
    <section className="settings-section">
      <div className="settings-intro">
        <h2>Connect an AI agent</h2>
        <p className="muted">
          Remora speaks the Model Context Protocol at <code>{origin}/mcp</code>. Agents can list pipelines, start builds, read failing logs, and propose
          pipeline changes as real commits. Give them a <strong>read</strong> token unless they need to act.
        </p>
      </div>
      <div className="seg" role="group" aria-label="Client">
        <button aria-pressed={client === "claude"} onClick={() => setClient("claude")}>Claude Code</button>
        <button aria-pressed={client === "json"} onClick={() => setClient("json")}>Other clients (JSON)</button>
      </div>
      {client === "claude" ? (
        <CopyField value={`claude mcp add --transport http remora ${origin}/mcp --header "Authorization: Bearer <token>"`} />
      ) : (
        <CopyField value={JSON.stringify({ mcpServers: { remora: { type: "http", url: `${origin}/mcp`, headers: { Authorization: "Bearer <token>" } } } }, null, 2)} />
      )}
      <p className="faint settings-tools">
        Tools: <code>list_pipelines</code> <code>list_builds</code> <code>get_build</code> <code>tail_logs</code> <code>list_machines</code> <code>get_pipeline_file</code>{" "}
        <code>validate_pipeline</code> · with write: <code>trigger_build</code> <code>cancel_build</code> <code>retry_build</code> <code>commit_pipeline</code>
      </p>
      <p className="faint settings-tools">
        Editor autocomplete for <code>remora.yml</code>: point the YAML extension at <code>{origin}/api/v1/schema/pipeline.json</code>.
      </p>
    </section>
  );
}

function Tokens() {
  const me = useMe();
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["tokens"], queryFn: api.tokens });
  const [name, setName] = useState("");
  const [scope, setScope] = useState<Scope>("read");
  const [created, setCreated] = useState<{ token: string; info: APIToken } | null>(null);
  const create = useMutation({
    mutationFn: () => api.post<{ token: string; info: APIToken }>("/api/v1/tokens", { name, scope }),
    onSuccess: (r) => {
      setCreated(r);
      setName("");
      qc.invalidateQueries({ queryKey: ["tokens"] });
    },
  });
  const del = useMutation({ mutationFn: (id: string) => api.del(`/api/v1/tokens/${id}`), onSuccess: () => qc.invalidateQueries({ queryKey: ["tokens"] }) });
  const fields = create.error instanceof ApiError ? create.error.fields : {};
  const submit = (e: FormEvent) => {
    e.preventDefault();
    create.mutate();
  };

  return (
    <section className="settings-section">
      <div className="settings-intro">
        <h2>API tokens</h2>
        <p className="muted">For people signing in, scripts, CI integrations and AI agents. Tokens are shown once and stored only as a hash.</p>
      </div>

      <form className="token-form" onSubmit={submit}>
        <div className="field" style={{ flex: 2 }}>
          <label htmlFor="t-name">Name</label>
          <input id="t-name" className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="claude-code, deploy-bot, alice…" aria-invalid={!!fields.name} />
          <FieldError msg={fields.name} />
        </div>
        <fieldset className="field scope-pick" style={{ flex: 3 }}>
          <legend className="field-label">Scope</legend>
          <div className="seg">
            {SCOPES.map((s) => (
              <button type="button" key={s.value} aria-pressed={scope === s.value} onClick={() => setScope(s.value)}>
                {s.label}
              </button>
            ))}
          </div>
          <span className="hint">{SCOPES.find((s) => s.value === scope)!.what}</span>
        </fieldset>
        <div className="field">
          <span className="field-label" aria-hidden>&nbsp;</span>
          <button className="btn btn-primary" disabled={!name.trim() || create.isPending}>
            {create.isPending ? "Creating…" : "Create token"}
          </button>
        </div>
      </form>
      {create.error && !Object.keys(fields).length && <ErrorNotice error={create.error} />}

      {created && (
        <div className="token-created" role="status">
          <p>
            <strong>{created.info.name}</strong> ({created.info.scope}) — copy it now, it won't be shown again.
          </p>
          <CopyField value={created.token} />
          <button className="btn btn-ghost btn-sm" onClick={() => setCreated(null)}>
            Done
          </button>
        </div>
      )}

      <table className="table">
        <thead>
          <tr>
            <th>Name</th>
            <th>Scope</th>
            <th>Created</th>
            <th>Last used</th>
            <th className="num"><span className="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {q.isPending ? (
            <SkeletonRows rows={2} cols={[40, 20, 30, 30, 10]} />
          ) : (
            q.data?.tokens.map((t) => (
              <tr key={t.id}>
                <td>
                  {t.name} {t.id === me.tokenId && <span className="faint">(you)</span>}
                </td>
                <td className="mono">{t.scope}</td>
                <td className="muted"><Ago iso={t.createdAt} /></td>
                <td className="muted">{t.lastUsedAt ? <Ago iso={t.lastUsedAt} /> : "never"}</td>
                <td className="num">
                  <button
                    className="btn btn-ghost btn-icon btn-sm"
                    aria-label={`Revoke ${t.name}`}
                    title={t.id === me.tokenId ? "You're signed in with this token" : "Revoke"}
                    disabled={t.id === me.tokenId}
                    onClick={() => window.confirm(`Revoke "${t.name}"? Anything using it stops working immediately.`) && del.mutate(t.id)}
                  >
                    <Trash2 />
                  </button>
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>
      {del.error && <ErrorNotice error={del.error} />}
    </section>
  );
}
