import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, ExternalLink, RefreshCw } from "lucide-react";
import { api, type Pipeline, type WebhookInfo } from "../lib/api";
import { Ago, CopyField, ErrorNotice, StatusIcon } from "../components/ui";

const FORGE_NAME = { github: "GitHub", gitlab: "GitLab" } as const;

/** Webhook + commit-status settings for one pipeline (admin only). */
export function PipelineConnect({ p }: { p: Pipeline }) {
  const qc = useQueryClient();
  const key = ["webhook", p.id];
  const q = useQuery({ queryKey: key, queryFn: () => api.get<WebhookInfo>(`/api/v1/pipelines/${p.id}/webhook`), refetchInterval: 5000 });
  const [reveal, setReveal] = useState(false);
  const [confirmRotate, setConfirmRotate] = useState(false);
  const setHook = useMutation({
    mutationFn: (on: boolean) => (on ? api.post<WebhookInfo>(`/api/v1/pipelines/${p.id}/webhook`) : api.del<WebhookInfo>(`/api/v1/pipelines/${p.id}/webhook`)),
    onSuccess: (info) => {
      qc.setQueryData(key, info);
      qc.invalidateQueries({ queryKey: ["pipeline", p.slug] });
      setConfirmRotate(false);
    },
  });
  const setReport = useMutation({
    mutationFn: (on: boolean) => api.patch<Pipeline>(`/api/v1/pipelines/${p.id}`, { reportStatus: on }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: key });
      qc.invalidateQueries({ queryKey: ["pipeline", p.slug] });
    },
  });

  if (q.error) return <ErrorNotice error={q.error} onRetry={() => q.refetch()} />;
  const w = q.data;
  if (!w) return <section className="connect" aria-busy="true"><h3>Webhook</h3><span className="skel" style={{ width: "60%", height: 14 }} /></section>;
  const host = w.forge ? FORGE_NAME[w.forge.kind] : "your Git host";
  const secretField = w.forge?.kind === "gitlab" ? "Secret token" : "Secret";

  return (
    <>
      <section className="connect" aria-labelledby="hook-h">
        <div className="connect-head">
          <h3 id="hook-h">Webhook</h3>
          <HookState w={w} />
        </div>
        <p className="muted">
          Builds start the moment you push, instead of on the next poll. Remora checks every delivery's signature against this
          pipeline's secret, builds pushes to <code>{p.branch}</code>, and builds pull requests when <code>remora.yml</code> has{" "}
          <code>on: pull_request</code>.
        </p>
        {w.enabled ? (
          <>
            <ol className="connect-steps">
              <li>
                {w.setupUrl ? (
                  <a href={w.setupUrl} target="_blank" rel="noreferrer">
                    Open {host}'s webhook settings for {w.forge?.repo} <ExternalLink size={12} />
                  </a>
                ) : (
                  <>Open the webhook settings of your repository on {host}.</>
                )}
              </li>
              <li>
                <span className="connect-label">Payload URL</span>
                <CopyField value={w.url} />
              </li>
              {w.forge?.kind !== "gitlab" && (
                <li>
                  <span className="connect-label">Content type:</span> <code>application/json</code>
                </li>
              )}
              <li>
                <span className="connect-label">{secretField}</span>
                <CopyField value={w.secret ?? ""} display={reveal ? w.secret : "rmw_" + "•".repeat(24)} />
                <button type="button" className="linklike" onClick={() => setReveal((r) => !r)}>
                  {reveal ? "Hide" : "Show"} secret
                </button>
              </li>
              <li>
                {w.forge?.kind === "gitlab" ? (
                  <>
                    Trigger: <strong>Push events</strong> and <strong>Merge request events</strong>.
                  </>
                ) : (
                  <>
                    Events: <strong>Let me select individual events</strong> → <strong>Pushes</strong> and <strong>Pull requests</strong>.
                  </>
                )} Save, and the first delivery shows up here.
              </li>
            </ol>
            <p className="faint connect-note">
              Other hosts: Gitea and Forgejo sign deliveries the same way. Anything else can <code>POST</code> the push JSON with an{" "}
              <code>X-Remora-Token</code> header set to the secret.
            </p>
            <div className="form-actions">
              {confirmRotate ? (
                <>
                  <span className="muted">The old secret stops working immediately.</span>
                  <button type="button" className="btn btn-danger btn-sm" onClick={() => setHook.mutate(true)} disabled={setHook.isPending}>
                    Make a new secret
                  </button>
                  <button type="button" className="btn btn-secondary btn-sm" onClick={() => setConfirmRotate(false)}>
                    Keep it
                  </button>
                </>
              ) : (
                <>
                  <button type="button" className="btn btn-secondary btn-sm" onClick={() => setConfirmRotate(true)}>
                    <RefreshCw /> New secret
                  </button>
                  <button type="button" className="btn btn-secondary btn-sm" onClick={() => setHook.mutate(false)} disabled={setHook.isPending}>
                    Turn off webhook
                  </button>
                </>
              )}
            </div>
          </>
        ) : (
          <div className="form-actions">
            <button type="button" className="btn btn-secondary" onClick={() => setHook.mutate(true)} disabled={setHook.isPending}>
              Turn on webhook
            </button>
            <span className="faint">Until then, Remora checks for new commits on a timer.</span>
          </div>
        )}
        {setHook.error && <ErrorNotice error={setHook.error} />}
      </section>

      <section className="connect" aria-labelledby="status-h">
        <div className="connect-head">
          <h3 id="status-h">Commit statuses</h3>
          <StatusState w={w} />
        </div>
        {w.forge ? (
          <>
            <label className="check">
              <input type="checkbox" checked={w.reportStatus} disabled={setReport.isPending} onChange={(e) => setReport.mutate(e.target.checked)} />
              <span>
                Show build results on {host} commits and pull requests as <code>remora/{p.slug}</code>
              </span>
            </label>
            {w.reportStatus && !w.hasRepoToken && (
              <div className="notice warn">
                <AlertTriangle />
                <div>
                Add an access token above so Remora can post statuses.{" "}
                {w.forge.kind === "github" ? (
                  <>A fine-grained token needs <strong>Commit statuses: Read and write</strong> (and Contents: Read).</>
                ) : (
                  <>The token needs the <strong>api</strong> scope.</>
                )}
                </div>
              </div>
            )}
            {w.lastStatus?.error && (
              <div className="notice error" role="alert">
                <AlertTriangle />
                <div>Build #{w.lastStatus.build}: {w.lastStatus.error}</div>
              </div>
            )}
          </>
        ) : (
          <p className="muted">
            Available for GitHub and GitLab repositories. This pipeline's repository isn't hosted on either, so results stay in Remora.
          </p>
        )}
        {setReport.error && <ErrorNotice error={setReport.error} />}
      </section>
    </>
  );
}

function HookState({ w }: { w: WebhookInfo }) {
  if (!w.enabled) return <span className="connect-state faint">Off</span>;
  const r = w.lastReceived;
  if (!r) return <span className="connect-state faint">Waiting for the first delivery</span>;
  const ok = r.status < 300;
  return (
    <span className={`connect-state ${ok ? "" : "bad"}`} title={r.result}>
      <StatusIcon status={ok ? "success" : "failed"} size={14} />
      {ok ? "Received" : "Rejected"} {r.event} <Ago iso={r.at} /> — {r.result}
    </span>
  );
}

function StatusState({ w }: { w: WebhookInfo }) {
  if (!w.forge || !w.reportStatus) return <span className="connect-state faint">Off</span>;
  if (!w.hasRepoToken) return <span className="connect-state faint">Needs a token</span>;
  const s = w.lastStatus;
  if (!s) return <span className="connect-state faint">Posts on the next build</span>;
  return (
    <span className={`connect-state ${s.error ? "bad" : ""}`}>
      <StatusIcon status={s.error ? "failed" : "success"} size={14} />
      {s.error ? "Failed" : "Posted"} “{s.state}” for #{s.build} <Ago iso={s.at} />
    </span>
  );
}
