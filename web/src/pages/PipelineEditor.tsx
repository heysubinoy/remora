import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useBlocker } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CircleAlert, GitCommitHorizontal, Plus, Undo2, PauseCircle, CheckCircle2 } from "lucide-react";
import { api, ApiError, type Analysis, type Build, type Commit, type Secret } from "../lib/api";
import { shortSha } from "../lib/format";
import { ErrorNotice } from "../components/ui";
import { JobGraph } from "../components/JobGraph";
import { YamlEditor, type LineRange } from "../editor/YamlEditor";
import { Inspector } from "../editor/Inspector";
import * as M from "../editor/model";
import { usePipeline } from "./Pipeline";
import { useCan } from "../components/Shell";

function lineOf(text: string, offset: number) {
  let n = 1;
  for (let i = 0; i < offset && i < text.length; i++) if (text.charCodeAt(i) === 10) n++;
  return n;
}

export function PipelineEditor() {
  const p = usePipeline();
  const can = useCan();
  const readOnly = !can("write");
  const qc = useQueryClient();
  const file = useQuery({ queryKey: ["pipeline-file", p.id], queryFn: () => api.pipelineFile(p.id), staleTime: Infinity, refetchOnWindowFocus: false });

  const [base, setBase] = useState<{ sha: string; content: string } | null>(null);
  const [text, setText] = useState("");
  const [selected, setSelected] = useState<string | null>(null);
  const [hovered, setHovered] = useState<string | null>(null);
  const [cursorJob, setCursorJob] = useState<string | null>(null);
  const [flash, setFlash] = useState<(LineRange & { id: number }) | null>(null);
  const [jump, setJump] = useState<{ line: number; id: number } | null>(null);
  const [graphError, setGraphError] = useState<string | null>(null);
  const [analysis, setAnalysis] = useState<Analysis | null>(null);
  const flashId = useRef(0);

  // Load the file once; later reloads are explicit (after commit or conflict).
  useEffect(() => {
    if (file.data && !base) {
      setBase({ sha: file.data.commit.sha, content: file.data.exists ? file.data.content : "" });
      setText(file.data.content);
      setAnalysis(file.data.analysis);
    }
  }, [file.data, base]);

  const model = useMemo(() => M.readModel(text), [text]);
  const lastGood = useRef<M.Model>(model);
  if (model.ok) lastGood.current = model;
  const shown = model.ok ? model : lastGood.current;
  const frozen = !model.ok;

  const secretsQ = useQuery({ queryKey: ["secrets", p.id], queryFn: () => api.get<{ secrets: Secret[] }>(`/api/v1/pipelines/${p.id}/secrets`) });

  // Server validation (authoritative: cycles, unknown needs, fleet warnings).
  useEffect(() => {
    if (!base) return;
    const t = window.setTimeout(() => {
      api.validate(text, p.id).then(setAnalysis).catch(() => {});
    }, 350);
    return () => window.clearTimeout(t);
  }, [text, base, p.id, secretsQ.data]);

  const problems = useMemo(() => {
    const list = analysis?.problems ?? [];
    if (model.syntaxError && !list.some((x) => x.severity === "error")) {
      return [{ line: model.syntaxError.line, column: 1, path: "", message: model.syntaxError.message, severity: "error" as const }];
    }
    return list;
  }, [analysis, model.syntaxError]);
  const errors = problems.filter((x) => x.severity === "error").length;
  const warnings = problems.length - errors;

  const machines = useQuery({ queryKey: ["machines"], queryFn: api.machines });
  const secretNames = useMemo(() => secretsQ.data?.secrets.map((s) => s.name) ?? [], [secretsQ.data]);
  const labelSuggestions = useMemo(() => {
    const s = new Set<string>();
    machines.data?.machines.forEach((m) => [...m.labels, ...m.autoLabels, m.name].forEach((l) => s.add(l)));
    return [...s].sort();
  }, [machines.data]);

  // Apply a graph/inspector edit: new text + flash the lines it touched.
  const apply = useCallback(
    (r: M.EditResult) => {
      if ("error" in r) {
        setGraphError(r.error);
        window.setTimeout(() => setGraphError(null), 3500);
        return;
      }
      setGraphError(null);
      const changed = M.changedLines(text, r.text);
      setText(r.text);
      if (changed) {
        flashId.current++;
        setFlash({ ...changed, id: flashId.current });
      }
    },
    [text],
  );
  useEffect(() => {
    if (!flash) return;
    const t = window.setTimeout(() => setFlash(null), 1000);
    return () => window.clearTimeout(t);
  }, [flash]);

  // The linked mark: which job's lines to highlight in the YAML.
  const focusKey = hovered ?? selected;
  const linked = useMemo<LineRange | null>(() => {
    const j = shown.jobs.find((x) => x.key === focusKey);
    if (!j || frozen) return null;
    return { from: lineOf(text, j.from), to: lineOf(text, Math.max(j.from, j.to - 1)) };
  }, [focusKey, shown, text, frozen]);

  const onCursorLine = useCallback(
    (line: number) => {
      const j = model.jobs.find((x) => line >= lineOf(text, x.from) && line <= lineOf(text, Math.max(x.from, x.to - 1)));
      setCursorJob(j?.key ?? null);
    },
    [model, text],
  );

  const selectedJob = shown.jobs.find((j) => j.key === selected);
  const dirty = base !== null && text !== base.content;

  // ---- commit ----
  const [commitOpen, setCommitOpen] = useState(false);
  const [message, setMessage] = useState("");
  const [runAfter, setRunAfter] = useState(true);
  const [result, setResult] = useState<{ commit: Commit; build?: Build } | null>(null);
  const commit = useMutation({
    mutationFn: () => api.put<{ commit: Commit; build?: Build; triggerError?: string }>(`/api/v1/pipelines/${p.id}/file`, { baseSha: base?.sha ?? "", content: text, message: message.trim() || `Update ${p.path} from Remora`, trigger: runAfter }),
    onSuccess: (r) => {
      setBase({ sha: r.commit.sha, content: text });
      setResult(r);
      setCommitOpen(false);
      setMessage("");
      qc.invalidateQueries({ queryKey: ["builds"] });
      qc.invalidateQueries({ queryKey: ["pipelines"] });
    },
  });
  const conflict = commit.error instanceof ApiError && commit.error.status === 409;

  const reload = async (keepClipboard: boolean) => {
    if (keepClipboard) await navigator.clipboard.writeText(text).catch(() => {});
    const f = await qc.fetchQuery({ queryKey: ["pipeline-file", p.id], queryFn: () => api.pipelineFile(p.id), staleTime: 0 });
    setBase({ sha: f.commit.sha, content: f.exists ? f.content : "" });
    setText(f.content);
    setAnalysis(f.analysis);
    commit.reset();
  };

  // Don't lose work: warn before leaving with uncommitted changes.
  const blocker = useBlocker(({ currentLocation, nextLocation }) => dirty && currentLocation.pathname !== nextLocation.pathname);
  useEffect(() => {
    if (blocker.state === "blocked") {
      if (window.confirm("You have uncommitted changes to the pipeline. Leave and discard them?")) blocker.proceed();
      else blocker.reset();
    }
  }, [blocker]);
  useEffect(() => {
    const h = (e: BeforeUnloadEvent) => {
      if (dirty) e.preventDefault();
    };
    window.addEventListener("beforeunload", h);
    return () => window.removeEventListener("beforeunload", h);
  }, [dirty]);

  // Keyboard: Ctrl/Cmd+S opens the commit popover.
  useEffect(() => {
    const h = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key === "s") {
        e.preventDefault();
        if (dirty && !errors && !readOnly) setCommitOpen(true);
      }
    };
    window.addEventListener("keydown", h);
    return () => window.removeEventListener("keydown", h);
  }, [dirty, errors, readOnly]);

  if (file.error)
    return (
      <div className="pipeline-section">
        <ErrorNotice error={file.error} onRetry={() => file.refetch()} />
      </div>
    );
  if (!base) return <div className="editor-skel" aria-busy="true"><span className="skel" /><span className="skel" /></div>;

  const addJob = () => {
    const key = M.uniqueKey(shown, "job");
    const last = selected ?? undefined;
    apply(M.addJob(text, key, last ? [last] : []));
    setSelected(key);
  };

  return (
    <div className="editor">
      <div className="editor-bar">
        <div className="editor-file">
          <span className="mono">{p.path}</span>
          <span className="faint">on</span>
          <span className="mono">{p.branch}</span>
          <span className="faint mono" title={`Editing on top of ${base.sha}`}>
            @ {shortSha(base.sha)}
          </span>
          {!file.data?.exists && !result && <span className="pill-new">new file</span>}
        </div>
        <div className="editor-state" role="status">
          {errors > 0 ? (
            <span className="st-failed"><CircleAlert size={15} aria-hidden /> {errors} error{errors > 1 ? "s" : ""}</span>
          ) : warnings > 0 ? (
            <span className="st-blocked"><AlertTriangle size={15} aria-hidden /> {warnings} warning{warnings > 1 ? "s" : ""}</span>
          ) : (
            <span className="st-success"><CheckCircle2 size={15} aria-hidden /> Valid</span>
          )}
          <span className="faint">{dirty ? "Uncommitted changes" : "In sync with Git"}</span>
        </div>
        <div className="page-actions" style={{ position: "relative" }}>
          <button className="btn btn-ghost" onClick={() => setText(base.content || file.data?.content || "")} disabled={!dirty || readOnly}>
            <Undo2 /> Discard
          </button>
          <button className="btn btn-primary" onClick={() => setCommitOpen((o) => !o)} disabled={!dirty || errors > 0 || readOnly} aria-expanded={commitOpen} title={readOnly ? "Your token is read-only" : errors ? "Fix the errors first" : "Commit to Git (Ctrl+S)"}>
            <GitCommitHorizontal /> Commit
          </button>
          {commitOpen && (
            <form
              className="popover commit-pop"
              onSubmit={(e) => {
                e.preventDefault();
                commit.mutate();
              }}
            >
              <div className="field">
                <label htmlFor="cmsg">Commit message</label>
                <input id="cmsg" className="input" autoFocus value={message} onChange={(e) => setMessage(e.target.value)} placeholder={`Update ${p.path} from Remora`} onKeyDown={(e) => e.key === "Escape" && setCommitOpen(false)} />
              </div>
              <label className="check">
                <input type="checkbox" checked={runAfter} onChange={(e) => setRunAfter(e.target.checked)} /> Start a build from this commit
              </label>
              <p className="faint commit-note">
                Commits to <span className="mono">{p.branch}</span> as you. If someone pushed since you opened the editor, nothing is overwritten.
              </p>
              {commit.error && !conflict && <ErrorNotice error={commit.error} />}
              <div className="form-actions">
                <button className="btn btn-primary" disabled={commit.isPending}>
                  {commit.isPending ? "Committing…" : `Commit to ${p.branch}`}
                </button>
                <button type="button" className="btn btn-ghost" onClick={() => setCommitOpen(false)}>
                  Cancel
                </button>
              </div>
            </form>
          )}
        </div>
      </div>

      {conflict && (
        <div className="notice warn editor-notice" role="alert">
          <AlertTriangle />
          <div style={{ flex: 1 }}>{commit.error!.message}</div>
          <button className="btn btn-secondary btn-sm" onClick={() => reload(true)}>
            Load latest · copy my version
          </button>
        </div>
      )}
      {result && !dirty && (
        <div className="notice editor-notice" role="status">
          <CheckCircle2 className="st-success" />
          <div style={{ flex: 1 }}>
            Committed <span className="mono">{shortSha(result.commit.sha)}</span> to <span className="mono">{p.branch}</span>.
            {result.build && (
              <>
                {" "}
                <Link className="link" to={`/builds/${result.build.id}`}>
                  Build #{result.build.number} started →
                </Link>
              </>
            )}
          </div>
        </div>
      )}
      {readOnly && <div className="notice editor-notice">Your token is read-only — you can explore the pipeline but not change it.</div>}

      <div className="editor-split">
        <section className={`graph-pane ${selectedJob && !frozen ? "has-inspector" : ""}`} aria-label="Pipeline graph">
          <div className="graph-tools">
            <button className="btn btn-secondary btn-sm" onClick={addJob} disabled={frozen || readOnly}>
              <Plus /> Add job
            </button>
            <span className="faint graph-hint">Drag from a job's outgoing handle to another job to add a dependency.</span>
          </div>
          {frozen && (
            <div className="graph-frozen" role="status">
              <PauseCircle size={16} aria-hidden />
              <span>
                Graph paused — line {model.syntaxError?.line}: {model.syntaxError?.message}
              </span>
            </div>
          )}
          {graphError && (
            <div className="graph-toast" role="alert">
              {graphError}
            </div>
          )}
          <div className={`graph-canvas ${frozen ? "is-frozen" : ""}`}>
            {shown.jobs.length === 0 ? (
              <div className="graph-empty">
                <p>No jobs yet.</p>
                <button className="btn btn-secondary" onClick={addJob} disabled={readOnly}>
                  <Plus /> Add the first job
                </button>
              </div>
            ) : (
              <JobGraph
                editable={!readOnly && !frozen}
                frozen={frozen}
                jobs={shown.jobs.map((j) => ({ key: j.key, name: j.name, needs: j.needs, runsOn: j.runsOn, image: j.image, if: j.if, approval: j.approval, stepCount: j.steps.length }))}
                selected={selected}
                linked={cursorJob}
                hovered={hovered}
                onSelect={setSelected}
                onHover={setHovered}
                onConnect={(need, job) => apply(M.addNeed(text, job, need))}
                onRemoveEdge={(need, job) => apply(M.removeNeed(text, job, need))}
              />
            )}
          </div>
          {selectedJob && !frozen && (
            <Inspector
              key={selectedJob.key}
              job={selectedJob}
              text={text}
              apply={apply}
              onClose={() => setSelected(null)}
              onRenamed={setSelected}
              labelSuggestions={labelSuggestions}
              secretNames={secretNames}
              readOnly={readOnly}
            />
          )}
        </section>

        <section className="yaml-pane" aria-label="remora.yml">
          <YamlEditor value={text} onChange={setText} onCursorLine={onCursorLine} linked={linked} flash={flash} problems={problems} readOnly={readOnly} jump={jump} />
          {problems.length > 0 && (
            <ul className="problems" aria-label="Problems">
              {problems.map((x, i) => (
                <li key={i}>
                  <button onClick={() => setJump({ line: x.line, id: Date.now() })} className={x.severity === "error" ? "pr-error" : "pr-warning"}>
                    {x.severity === "error" ? <CircleAlert size={14} aria-hidden /> : <AlertTriangle size={14} aria-hidden />}
                    <span className="mono faint">L{x.line}</span>
                    <span>{x.message}</span>
                  </button>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </div>
  );
}
