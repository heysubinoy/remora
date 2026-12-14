import { useCallback, useState, type FormEvent } from "react";
import { Link, useNavigate } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle2, Pause, Play, Plus, Trash2, X, Loader, Terminal, KeyRound, Pencil } from "lucide-react";
import { api, ApiError, type Machine, type SSHProbe } from "../lib/api";
import { useChangeEvents } from "../lib/live";
import { Ago, CopyField, Empty, ErrorNotice, FieldError, LabelInput, Labels, SkeletonRows } from "../components/ui";
import { useCan } from "../components/Shell";

export function Machines({ adding = false }: { adding?: boolean }) {
  const q = useQuery({ queryKey: ["machines"], queryFn: api.machines, refetchInterval: 15000 });
  const can = useCan();
  const nav = useNavigate();
  const list = q.data?.machines ?? [];
  const queue = q.data?.queue ?? [];
  const stuck = queue.filter((j) => j.eligibleMachines === 0);
  const online = list.filter((m) => m.online).length;

  return (
    <div className={`machines-layout ${adding ? "with-panel" : ""}`}>
      <div className="page">
        <header className="page-head">
          <div>
            <h1>Machines</h1>
            <p>
              {list.length === 0 ? "Machines run your jobs. Add one with a single command." : `${online} of ${list.length} online${queue.length ? ` · ${queue.length} job${queue.length > 1 ? "s" : ""} waiting for a machine` : ""}.`}
            </p>
          </div>
          {can("admin") && list.length > 0 && !adding && (
            <Link to="/machines/new" className="btn btn-primary">
              <Plus /> Add machine
            </Link>
          )}
        </header>

        {stuck.length > 0 && (
          <div className="notice warn" role="status" style={{ marginBottom: "var(--s-6)" }}>
            <AlertTriangle />
            <div>
              {stuck.map((j) => (
                <div key={j.jobId}>
                  <Link className="link" to={`/builds/${j.buildId}`}>
                    {j.jobName}
                  </Link>{" "}
                  is waiting{j.since && <> since <Ago iso={j.since} /></>} — no online machine has{" "}
                  {j.runsOn.length ? j.runsOn.map((l) => <span key={l} className="tag">{l}</span>) : "a free slot"}.
                </div>
              ))}
            </div>
          </div>
        )}

        {q.error && <ErrorNotice error={q.error} onRetry={() => q.refetch()} />}
        {!q.isPending && !q.error && list.length === 0 ? (
          <Empty title="No machines yet" action={can("admin") && !adding ? <Link to="/machines/new" className="btn btn-primary"><Plus /> Add machine</Link> : undefined}>
            Any Linux, macOS or Windows box can run jobs. Install the agent with one command — it only makes outbound connections, so it works behind NAT and firewalls. Or connect a server over SSH with nothing installed.
          </Empty>
        ) : (
          <table className="table machines-table">
            <thead>
              <tr>
                <th>Machine</th>
                <th>Labels</th>
                <th>Running</th>
                <th className="num">Last seen</th>
                <th className="num"><span className="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>{q.isPending ? <SkeletonRows rows={3} cols={[50, 60, 40, 30, 20]} /> : list.map((m) => <MachineRow key={m.id} m={m} admin={can("admin")} />)}</tbody>
          </table>
        )}
      </div>
      {adding && <AddMachinePanel onClose={() => nav("/machines")} />}
    </div>
  );
}

function MachineRow({ m, admin }: { m: Machine; admin: boolean }) {
  const qc = useQueryClient();
  const [editing, setEditing] = useState(false);
  const [labels, setLabels] = useState(m.labels);
  const patch = useMutation({
    mutationFn: (body: Partial<Pick<Machine, "paused" | "labels" | "concurrency">>) => api.patch<Machine>(`/api/v1/machines/${m.id}`, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["machines"] });
      setEditing(false);
    },
  });
  const del = useMutation({ mutationFn: () => api.del(`/api/v1/machines/${m.id}`), onSuccess: () => qc.invalidateQueries({ queryKey: ["machines"] }) });
  const state = m.paused ? "paused" : m.online ? (m.running.length ? "busy" : "online") : "offline";

  return (
    <tr>
      <td>
        <div className="m-name">
          <span className={`health h-${state}`} aria-hidden />
          <span className="mono">{m.name}</span>
          <span className="faint m-kind">{m.kind === "ssh" ? "SSH" : "agent"}</span>
        </div>
        <div className="faint m-sub">
          <span className="sr-only">{state}. </span>
          {state === "offline" ? "Offline" : state === "paused" ? "Paused — takes no new jobs" : state === "busy" ? `Busy · ${m.running.length}/${m.concurrency} slots` : `Idle · ${m.concurrency} slot${m.concurrency > 1 ? "s" : ""}`}
          {m.os && ` · ${m.os}/${m.arch}`}
          {m.kind === "ssh" && m.sshHost && ` · ${m.sshUser}@${m.sshHost}`}
        </div>
      </td>
      <td>
        {editing ? (
          <div className="label-edit">
            <LabelInput id={`labels-${m.id}`} value={labels} onChange={setLabels} placeholder="e.g. gpu, eu-west" />
            <button className="btn btn-secondary btn-sm" onClick={() => patch.mutate({ labels })} disabled={patch.isPending}>Save</button>
            <button className="btn btn-ghost btn-sm" onClick={() => { setLabels(m.labels); setEditing(false); }}>Cancel</button>
          </div>
        ) : (
          <div className="label-view">
            <Labels labels={m.labels} auto={m.autoLabels} />
            {admin && (
              <button className="btn btn-ghost btn-icon btn-sm" aria-label={`Edit labels for ${m.name}`} onClick={() => setEditing(true)}>
                <Pencil size={13} />
              </button>
            )}
          </div>
        )}
      </td>
      <td>
        {m.running.length ? (
          <div className="m-running">
            {m.running.map((r) => (
              <Link key={r.jobId} to={`/builds/${r.buildId}?job=${encodeURIComponent(r.jobName)}`} className="link truncate">
                {r.pipeline} #{r.number} · {r.jobName}
              </Link>
            ))}
          </div>
        ) : (
          <span className="faint">—</span>
        )}
      </td>
      <td className="num muted">
        <Ago iso={m.lastSeenAt} />
      </td>
      <td className="num">
        {admin && (
          <div className="row-actions">
            <button className="btn btn-ghost btn-sm" onClick={() => patch.mutate({ paused: !m.paused })} disabled={patch.isPending}>
              {m.paused ? <><Play /> Resume</> : <><Pause /> Pause</>}
            </button>
            <button
              className="btn btn-ghost btn-icon btn-sm"
              aria-label={`Remove ${m.name}`}
              title="Remove machine"
              onClick={() => {
                if (window.confirm(`Remove ${m.name}? ${m.kind === "agent" ? "Its agent will stop being accepted." : "Remora will stop connecting to it."}${m.running.length ? " Its running jobs will fail." : ""}`)) del.mutate();
              }}
            >
              <Trash2 />
            </button>
          </div>
        )}
        {(patch.error || del.error) && <div className="error">{(patch.error || del.error)!.message}</div>}
      </td>
    </tr>
  );
}

// ---------- add machine ----------

function slugHost(h: string) {
  return h.toLowerCase().replace(/[^a-z0-9-]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 63) || "server";
}

function AddMachinePanel({ onClose }: { onClose: () => void }) {
  const [tab, setTab] = useState<"agent" | "ssh">("agent");
  return (
    <aside className="side-panel" aria-label="Add machine">
      <div className="side-head">
        <h2>Add a machine</h2>
        <button className="btn btn-ghost btn-icon" onClick={onClose} aria-label="Close">
          <X />
        </button>
      </div>
      <div className="seg seg-full" role="tablist">
        <button role="tab" aria-selected={tab === "agent"} aria-pressed={tab === "agent"} onClick={() => setTab("agent")}>
          <Terminal size={14} /> &nbsp;Install agent
        </button>
        <button role="tab" aria-selected={tab === "ssh"} aria-pressed={tab === "ssh"} onClick={() => setTab("ssh")}>
          <KeyRound size={14} /> &nbsp;Connect over SSH
        </button>
      </div>
      {tab === "agent" ? <AgentInstall /> : <SSHConnect onDone={onClose} />}
    </aside>
  );
}

type JoinResp = { token: string; joinToken: { expiresAt: string }; commands: { unix: string; windows: string; docker: string } };

function AgentInstall() {
  const [labels, setLabels] = useState<string[]>([]);
  const [os, setOs] = useState<"unix" | "windows" | "docker">("unix");
  const [joined, setJoined] = useState<string[]>([]);
  const qc = useQueryClient();
  const create = useMutation({ mutationFn: () => api.post<JoinResp>("/api/v1/join-tokens", { labels, ttlHours: 24 }) });
  const before = qc.getQueryData<{ machines: Machine[] }>(["machines"])?.machines.map((m) => m.id) ?? [];
  const [known] = useState(() => new Set(before));

  // The moment a new machine registers, say so — that's the whole point.
  useChangeEvents(
    useCallback(
      (e) => {
        if (e.type !== "machine" || !e.machineId || known.has(e.machineId) || !create.data) return;
        known.add(e.machineId);
        api.machines().then((r) => {
          const m = r.machines.find((x) => x.id === e.machineId);
          if (m) setJoined((j) => [...j, m.name]);
        });
      },
      [known, create.data],
    ),
  );

  return (
    <div className="side-body">
      <p className="muted">
        Runs on Linux, macOS and Windows. The agent only makes outbound HTTPS requests to this server — no open ports, no SSH keys. OS, CPU and Docker are detected and added as labels.
      </p>
      <div className="field">
        <label htmlFor="join-labels">Extra labels <span className="faint">(optional)</span></label>
        <LabelInput id="join-labels" value={labels} onChange={setLabels} placeholder="e.g. gpu, eu-west, big" />
        <span className="hint">Jobs pick machines with <code>runs-on</code>. The machine's name is a label too.</span>
      </div>
      {!create.data ? (
        <button className="btn btn-primary" onClick={() => create.mutate()} disabled={create.isPending}>
          {create.isPending ? "Creating…" : "Get install command"}
        </button>
      ) : (
        <>
          <div className="seg" role="group" aria-label="Platform">
            {(["unix", "windows", "docker"] as const).map((k) => (
              <button key={k} aria-pressed={os === k} onClick={() => setOs(k)}>
                {k === "unix" ? "Linux / macOS" : k === "windows" ? "Windows" : "Docker"}
              </button>
            ))}
          </div>
          <CopyField value={create.data.commands[os]} />
          <p className="faint join-note">
            {os === "unix" && "Run as root to install a systemd service; otherwise it starts in the background for your user."}
            {os === "windows" && "Run in PowerShell. Installs a scheduled task that starts at logon."}
            {os === "docker" && "Mounts the Docker socket so jobs can use `image:`."}{" "}
            The command works for 24 hours and for any number of machines.
          </p>
          <div className={`join-wait ${joined.length ? "done" : ""}`} role="status" aria-live="polite">
            {joined.length === 0 ? (
              <>
                <span className="join-line"><Loader size={15} className="spin" aria-hidden /> Waiting for a machine to connect…</span>
              </>
            ) : (
              joined.map((n) => (
                <div key={n} className="join-line">
                  <CheckCircle2 size={15} className="st-success" aria-hidden /> <span className="mono">{n}</span> joined and is ready for jobs.
                </div>
              ))
            )}
          </div>
        </>
      )}
      {create.error && <ErrorNotice error={create.error} />}
    </div>
  );
}

function SSHConnect({ onDone }: { onDone: () => void }) {
  const qc = useQueryClient();
  const [f, setF] = useState({ name: "", host: "", port: "22", user: "", privateKey: "" });
  const [labels, setLabels] = useState<string[]>([]);
  const [verified, setVerified] = useState(false);
  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => {
    setF((x) => ({ ...x, [k]: e.target.value }));
    if (k !== "name") {
      probe.reset();
      setVerified(false);
    }
  };
  const body = () => ({ ...f, port: Number(f.port) || 22, labels });
  const probe = useMutation({ mutationFn: () => api.post<SSHProbe>("/api/v1/machines/ssh/probe", body()) });
  const create = useMutation({
    mutationFn: () => api.post<Machine>("/api/v1/machines/ssh", { ...body(), name: f.name || slugHost(probe.data?.hostname ?? ""), fingerprint: probe.data?.fingerprint }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["machines"] });
      onDone();
    },
  });
  const fields = { ...(probe.error instanceof ApiError ? probe.error.fields : {}), ...(create.error instanceof ApiError ? create.error.fields : {}) };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!probe.data) probe.mutate();
    else create.mutate();
  };

  return (
    <form className="side-body" onSubmit={submit} noValidate>
      <p className="muted">Nothing to install. Remora connects with a key you provide, pins the host key, and runs jobs in <code>~/.remora/work</code>.</p>
      <div className="form-row">
        <div className="field" style={{ flex: 3 }}>
          <label htmlFor="ssh-host">Host</label>
          <input id="ssh-host" className="input mono" value={f.host} onChange={set("host")} placeholder="10.0.0.12 or build.example.com" aria-invalid={!!fields.host} />
          <FieldError msg={fields.host} />
        </div>
        <div className="field" style={{ flex: 1 }}>
          <label htmlFor="ssh-port">Port</label>
          <input id="ssh-port" className="input mono" value={f.port} onChange={set("port")} inputMode="numeric" />
        </div>
      </div>
      <div className="field">
        <label htmlFor="ssh-user">User</label>
        <input id="ssh-user" className="input mono" value={f.user} onChange={set("user")} placeholder="deploy" aria-invalid={!!fields.user} />
        <FieldError msg={fields.user} />
      </div>
      <div className="field">
        <label htmlFor="ssh-key">Private key</label>
        <textarea id="ssh-key" className="textarea mono" rows={5} value={f.privateKey} onChange={set("privateKey")} placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" spellCheck={false} aria-invalid={!!fields.privateKey} />
        <span className="hint">Use a dedicated key without a passphrase. It's encrypted at rest and never shown again.</span>
        <FieldError msg={fields.privateKey} />
      </div>

      {probe.data && (
        <div className="verify">
          <div className="caps">Verify this is the right server</div>
          <dl>
            <dt>Host key</dt>
            <dd className="mono">{probe.data.fingerprint}</dd>
            <dt>Key type</dt>
            <dd className="mono">{probe.data.keyType}</dd>
            <dt>Detected</dt>
            <dd>
              {probe.data.hostname} · {probe.data.os}/{probe.data.arch}
            </dd>
          </dl>
          <p className="faint">
            Compare with <code>ssh-keygen -lf /etc/ssh/ssh_host_{probe.data.keyType.replace("ssh-", "").replace("ecdsa-sha2-nistp256", "ecdsa")}_key.pub</code> on the server.
          </p>
          <label className="check">
            <input type="checkbox" checked={verified} onChange={(e) => setVerified(e.target.checked)} /> The fingerprint matches
          </label>
          <div className="field">
            <label htmlFor="ssh-name">Machine name</label>
            <input id="ssh-name" className="input mono" value={f.name} placeholder={slugHost(probe.data.hostname)} onChange={set("name")} aria-invalid={!!fields.name} />
            <FieldError msg={fields.name} />
          </div>
          <div className="field">
            <label htmlFor="ssh-labels">Extra labels</label>
            <LabelInput id="ssh-labels" value={labels} onChange={setLabels} placeholder="optional" />
          </div>
        </div>
      )}

      {probe.error && !Object.keys(fields).length && <ErrorNotice error={probe.error} />}
      {create.error && !Object.keys(fields).length && <ErrorNotice error={create.error} />}
      <div className="form-actions">
        {!probe.data ? (
          <button className="btn btn-primary" disabled={probe.isPending || !f.host || !f.user || !f.privateKey}>
            {probe.isPending ? "Connecting…" : "Test connection"}
          </button>
        ) : (
          <button className="btn btn-primary" disabled={!verified || create.isPending}>
            {create.isPending ? "Adding…" : "Add machine"}
          </button>
        )}
      </div>
    </form>
  );
}
