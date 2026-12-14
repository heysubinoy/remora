import { useEffect, useMemo, useRef, useState } from "react";
import { ChevronRight, ArrowDownToLine } from "lucide-react";
import type { Job } from "../lib/api";
import { parseAnsi, isSystemLine } from "../lib/ansi";
import { duration } from "../lib/format";
import { StatusIcon } from "./ui";

const STEP_MARK = "\x1estep:";
const MAX_LINES = 20000;
const encoder = new TextEncoder();

/** Streams a job's log over SSE, resuming from the last byte offset. */
function useJobLog(jobId: string, active: boolean) {
  const [text, setText] = useState("");
  const [done, setDone] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    setText("");
    setDone(false);
    setError(null);
    let offset = 0;
    let es: EventSource | null = null;
    let closed = false;
    let retry: number | undefined;
    const open = () => {
      es = new EventSource(`/api/v1/jobs/${jobId}/log/stream?offset=${offset}`, { withCredentials: true });
      es.addEventListener("log", (m) => {
        // Offsets are byte positions in the log file; the server already
        // de-duplicates, we only track where to resume after a reconnect.
        const c = JSON.parse((m as MessageEvent).data) as { offset: number; data: string };
        const end = c.offset + encoder.encode(c.data).length;
        if (end <= offset) return;
        offset = end;
        setText((t) => t + c.data);
      });
      es.addEventListener("end", () => {
        setDone(true);
        es?.close();
      });
      es.onerror = () => {
        es?.close();
        if (closed) return;
        setError("Lost connection to the log stream — reconnecting…");
        retry = window.setTimeout(() => {
          setError(null);
          open();
        }, 2000);
      };
    };
    open();
    return () => {
      closed = true;
      es?.close();
      window.clearTimeout(retry);
    };
  }, [jobId, active]);
  return { text, done, error };
}

interface Section {
  step: number; // -1 = setup lines before the first step
  lines: string[];
  startLine: number;
}

function sectionize(text: string): Section[] {
  const lines = text.split("\n");
  if (lines[lines.length - 1] === "") lines.pop();
  const out: Section[] = [{ step: -1, lines: [], startLine: 1 }];
  let n = 1;
  for (const l of lines) {
    if (l.startsWith(STEP_MARK)) {
      out.push({ step: Number(l.slice(STEP_MARK.length)), lines: [], startLine: n });
      continue;
    }
    out[out.length - 1].lines.push(l);
    n++;
  }
  return out;
}

export function LogView({ job }: { job: Job }) {
  const active = job.status === "running";
  const { text, done, error } = useJobLog(job.id, active);
  const sections = useMemo(() => sectionize(text.length > 8_000_000 ? text.slice(-8_000_000) : text), [text]);
  const total = sections.reduce((n, s) => n + s.lines.length, 0);
  const [collapsed, setCollapsed] = useState<Record<number, boolean>>({});
  const [follow, setFollow] = useState(true);
  const box = useRef<HTMLDivElement>(null);

  // Auto-follow while running; stop following when the user scrolls up.
  useEffect(() => {
    if (follow && box.current) box.current.scrollTop = box.current.scrollHeight;
  }, [text, follow]);
  const onScroll = () => {
    const el = box.current;
    if (!el) return;
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
    if (atBottom !== follow) setFollow(atBottom);
  };

  // Failed step opens by default; successful steps collapse once the job is done.
  const isCollapsed = (s: Section) => {
    if (s.step in collapsed) return collapsed[s.step];
    if (!done) return false;
    const st = job.steps[s.step]?.status;
    return st === "success" && job.status !== "success" ? true : false;
  };

  const waiting = !text && (job.status === "queued" || job.status === "waiting" || job.status === "blocked");

  return (
    <div className="logview">
      <div className="log-scroll" ref={box} onScroll={onScroll} tabIndex={0} aria-label={`Log for ${job.name}`}>
        {waiting && <p className="log-empty">{job.status === "blocked" ? "Waiting for approval before this job runs." : job.status === "queued" ? "Waiting for a machine with matching labels…" : "Waiting for earlier jobs to finish."}</p>}
        {!waiting && !text && job.status === "skipped" && <p className="log-empty">Skipped — {job.error || "it did not need to run"}.</p>}
        {!waiting && !text && job.status === "cancelled" && <p className="log-empty">Cancelled before it started.</p>}
        {sections.map((s) => {
          if (s.step === -1 && s.lines.length === 0) return null;
          const step = job.steps[s.step];
          const shut = s.step >= 0 && isCollapsed(s);
          const shown = s.lines.length > MAX_LINES ? s.lines.slice(-MAX_LINES) : s.lines;
          return (
            <section key={s.step} className="log-section">
              {s.step >= 0 && (
                <button className="log-step" aria-expanded={!shut} onClick={() => setCollapsed((c) => ({ ...c, [s.step]: !shut }))}>
                  <ChevronRight className={shut ? "" : "open"} size={14} aria-hidden />
                  {step && <StatusIcon status={step.status} size={14} />}
                  <span className="log-step-name">{step?.name ?? `Step ${s.step + 1}`}</span>
                  <span className="mono faint">{step ? duration(step.startedAt, step.finishedAt) : ""}</span>
                </button>
              )}
              {!shut && (
                <pre className="log-lines">
                  {s.lines.length > MAX_LINES && <div className="log-line sys">… {s.lines.length - MAX_LINES} earlier lines hidden</div>}
                  {shown.map((l, i) => (
                    <div key={i} className={`log-line${isSystemLine(l) ? " sys" : ""}`}>
                      <span className="ln" aria-hidden>{s.startLine + i + (s.lines.length - shown.length)}</span>
                      <span className="lt">
                        {parseAnsi(l).map((sp, k) => (
                          <span key={k} className={sp.cls || undefined}>
                            {sp.text}
                          </span>
                        ))}
                      </span>
                    </div>
                  ))}
                </pre>
              )}
            </section>
          );
        })}
        {active && text && <div className="log-cursor" aria-hidden />}
      </div>
      <div className="log-foot">
        <span className="faint mono">{total.toLocaleString()} lines</span>
        {error && <span className="st-blocked">{error}</span>}
        {!follow && active && (
          <button className="btn btn-secondary btn-sm" onClick={() => setFollow(true)}>
            <ArrowDownToLine /> Follow output
          </button>
        )}
        <a className="btn btn-ghost btn-sm" href={`/api/v1/jobs/${job.id}/log`} target="_blank" rel="noreferrer">
          Raw log
        </a>
      </div>
    </div>
  );
}
