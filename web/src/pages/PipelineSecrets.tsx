import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, Plus } from "lucide-react";
import { api, ApiError, type Pipeline, type Secret } from "../lib/api";
import { Ago, ErrorNotice, FieldError } from "../components/ui";

/** Pipeline secrets: names are visible, values are write-only. */
export function PipelineSecrets({ p, canEdit }: { p: Pipeline; canEdit: boolean }) {
  const qc = useQueryClient();
  const key = ["secrets", p.id];
  const q = useQuery({ queryKey: key, queryFn: () => api.get<{ secrets: Secret[] }>(`/api/v1/pipelines/${p.id}/secrets`) });
  const [editing, setEditing] = useState<string | null>(null); // name being replaced, or "" for a new one
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null);
  const del = useMutation({
    mutationFn: (name: string) => api.del(`/api/v1/pipelines/${p.id}/secrets/${name}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: key });
      setConfirmDelete(null);
    },
  });
  const list = q.data?.secrets ?? [];

  return (
    <section className="connect" aria-labelledby="secrets-h">
      <div className="connect-head">
        <h3 id="secrets-h">Secrets</h3>
        {canEdit && editing === null && (
          <button type="button" className="btn btn-secondary btn-sm" onClick={() => setEditing("")}>
            <Plus /> Add secret
          </button>
        )}
      </div>
      <p className="muted">
        A job gets a secret as an environment variable when it lists it, e.g. <code>secrets: [NPM_TOKEN]</code>. Values are encrypted,
        never shown again, and masked as <code>***</code> in logs. Pull requests from forks never receive them.
      </p>
      {q.error && <ErrorNotice error={q.error} onRetry={() => q.refetch()} />}
      {editing === "" && <SecretForm p={p} onDone={() => setEditing(null)} />}
      {list.length > 0 ? (
        <ul className="secret-list">
          {list.map((s) =>
            editing === s.name ? (
              <li key={s.name}>
                <SecretForm p={p} name={s.name} onDone={() => setEditing(null)} />
              </li>
            ) : (
              <li key={s.name} className="secret-row">
                <KeyRound size={14} aria-hidden className="faint" />
                <code className="secret-name">{s.name}</code>
                <span className="faint secret-meta">
                  updated <Ago iso={s.updatedAt} />
                  {s.updatedBy && <> by {s.updatedBy}</>}
                </span>
                {canEdit &&
                  (confirmDelete === s.name ? (
                    <span className="secret-actions">
                      <span className="muted">Jobs using it will fail.</span>
                      <button type="button" className="btn btn-danger btn-sm" onClick={() => del.mutate(s.name)} disabled={del.isPending}>
                        Delete
                      </button>
                      <button type="button" className="btn btn-secondary btn-sm" onClick={() => setConfirmDelete(null)}>
                        Keep
                      </button>
                    </span>
                  ) : (
                    <span className="secret-actions">
                      <button type="button" className="btn btn-ghost btn-sm" onClick={() => setEditing(s.name)}>
                        Replace
                      </button>
                      <button type="button" className="btn btn-ghost btn-sm" onClick={() => setConfirmDelete(s.name)} aria-label={`Delete ${s.name}`}>
                        Delete
                      </button>
                    </span>
                  ))}
              </li>
            ),
          )}
        </ul>
      ) : (
        !q.isPending && editing === null && <p className="faint">No secrets yet.</p>
      )}
      {del.error && <ErrorNotice error={del.error} />}
    </section>
  );
}

function SecretForm({ p, name, onDone }: { p: Pipeline; name?: string; onDone: () => void }) {
  const qc = useQueryClient();
  const [n, setN] = useState(name ?? "");
  const [value, setValue] = useState("");
  const save = useMutation({
    mutationFn: () => api.put(`/api/v1/pipelines/${p.id}/secrets/${encodeURIComponent(n)}`, { value }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["secrets", p.id] });
      onDone();
    },
  });
  const fields = save.error instanceof ApiError ? save.error.fields : {};
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <form className="secret-form" onSubmit={submit}>
      <div className="field">
        <label htmlFor="sec-name">Name</label>
        <input
          id="sec-name"
          className="input mono"
          value={n}
          onChange={(e) => setN(e.target.value.toUpperCase().replace(/[-\s]/g, "_"))}
          readOnly={!!name}
          placeholder="NPM_TOKEN"
          autoFocus={!name}
          spellCheck={false}
          aria-invalid={!!fields.name}
        />
        <FieldError msg={fields.name} />
      </div>
      <div className="field">
        <label htmlFor="sec-value">{name ? "New value" : "Value"}</label>
        <textarea
          id="sec-value"
          className="input mono secret-value"
          value={value}
          onChange={(e) => setValue(e.target.value)}
          rows={value.includes("\n") ? 5 : 1}
          autoComplete="off"
          spellCheck={false}
          autoFocus={!!name}
          aria-invalid={!!fields.value}
        />
        <FieldError msg={fields.value} />
      </div>
      {save.error && !Object.keys(fields).length && <ErrorNotice error={save.error} />}
      <div className="form-actions">
        <button className="btn btn-primary btn-sm" disabled={!n || !value || save.isPending}>
          {save.isPending ? "Saving…" : name ? "Replace value" : "Save secret"}
        </button>
        <button type="button" className="btn btn-secondary btn-sm" onClick={onDone}>
          Cancel
        </button>
      </div>
    </form>
  );
}
