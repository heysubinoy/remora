import { useState, type ReactNode } from "react";
import { AlertTriangle, Check, CircleSlash, Copy, Hand, Loader, X, Circle, CircleDashed } from "lucide-react";
import type { BuildStatus, JobStatus, StepStatus } from "../lib/api";
import { ApiError } from "../lib/api";
import { duration, relative, absolute } from "../lib/format";
import { useTick } from "../lib/live";

type AnyStatus = BuildStatus | JobStatus | StepStatus;

const WORDS: Record<string, string> = {
  success: "Passed",
  failed: "Failed",
  running: "Running",
  queued: "Queued",
  waiting: "Waiting",
  blocked: "Needs approval",
  cancelled: "Cancelled",
  skipped: "Skipped",
  pending: "Pending",
};

export function statusWord(s: AnyStatus) {
  return WORDS[s] ?? s;
}

/** Status is always a shape + color (+ word where there is room). */
export function StatusIcon({ status, size = 16 }: { status: AnyStatus; size?: number }) {
  const p = { width: size, height: size, strokeWidth: 2.2, "aria-hidden": true } as const;
  switch (status) {
    case "success":
      return <span className="st-success"><CheckDisc {...p} /></span>;
    case "failed":
      return <span className="st-failed"><CrossDisc {...p} /></span>;
    case "running":
      return <span className="st-running"><Loader {...p} className="spin" /></span>;
    case "blocked":
      return <span className="st-blocked"><Hand {...p} /></span>;
    case "cancelled":
      return <span className="st-cancelled"><CircleSlash {...p} /></span>;
    case "skipped":
      return <span className="st-skipped"><CircleDashed {...p} /></span>;
    default:
      return <span className="st-queued"><Circle {...p} /></span>;
  }
}

// Filled discs read better than outlines at 16px for the two final states.
function CheckDisc(p: { width: number; height: number }) {
  return (
    <svg viewBox="0 0 16 16" width={p.width} height={p.height} aria-hidden>
      <circle cx="8" cy="8" r="7.5" fill="currentColor" />
      <path d="M4.8 8.3 7 10.4l4.2-4.6" fill="none" stroke="var(--c-bg)" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}
function CrossDisc(p: { width: number; height: number }) {
  return (
    <svg viewBox="0 0 16 16" width={p.width} height={p.height} aria-hidden>
      <circle cx="8" cy="8" r="7.5" fill="currentColor" />
      <path d="m5.5 5.5 5 5m0-5-5 5" fill="none" stroke="var(--c-bg)" strokeWidth="1.8" strokeLinecap="round" />
    </svg>
  );
}

export function Status({ status }: { status: AnyStatus }) {
  return (
    <span className={`status st-${status}`}>
      <StatusIcon status={status} />
      <span className="word">{statusWord(status)}</span>
    </span>
  );
}

/** A build's jobs as a strip of segments: real progress, not decoration. */
export function JobStrip({ jobs }: { jobs: { key: string; name: string; status: JobStatus }[] }) {
  if (!jobs.length) return <span className="faint">—</span>;
  return (
    <span className="jobstrip" aria-label={jobs.map((j) => `${j.name}: ${statusWord(j.status)}`).join(", ")}>
      {jobs.map((j) => (
        <span key={j.key} className={`seg-${j.status}`} title={`${j.name} — ${statusWord(j.status)}`} />
      ))}
    </span>
  );
}

/** Live-updating elapsed time for running things. */
export function Elapsed({ start, end }: { start?: string; end?: string }) {
  useTick(1000, !!start && !end);
  return <span className="mono tnum">{duration(start, end)}</span>;
}

export function Ago({ iso }: { iso?: string }) {
  useTick(30000);
  return (
    <time dateTime={iso} title={absolute(iso)} className="nowrap">
      {relative(iso)}
    </time>
  );
}

export function CopyField({ value, label = "Copy", display }: { value: string; label?: string; display?: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="copy">
      <code>{display ?? value}</code>
      <button
        type="button"
        onClick={async () => {
          await navigator.clipboard.writeText(value);
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1600);
        }}
        aria-label={`${label} to clipboard`}
      >
        {copied ? <Check /> : <Copy />}
        {copied ? "Copied" : label}
      </button>
    </div>
  );
}

export function ErrorNotice({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  const msg = error instanceof ApiError || error instanceof Error ? error.message : String(error);
  return (
    <div className="notice error" role="alert">
      <AlertTriangle />
      <div style={{ flex: 1 }}>
        <div>{msg}</div>
      </div>
      {onRetry && (
        <button className="btn btn-secondary btn-sm" onClick={onRetry}>
          Try again
        </button>
      )}
    </div>
  );
}

export function Empty({ title, children, action }: { title: string; children: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <h3>{title}</h3>
      <p>{children}</p>
      {action}
    </div>
  );
}

/** Skeleton rows that match a table's final layout (no layout shift). */
export function SkeletonRows({ rows = 6, cols }: { rows?: number; cols: number[] }) {
  return (
    <>
      {Array.from({ length: rows }, (_, r) => (
        <tr key={r} aria-hidden>
          {cols.map((w, c) => (
            <td key={c}>
              <span className="skel" style={{ width: `${w}%` }} />
            </td>
          ))}
        </tr>
      ))}
    </>
  );
}

export function Labels({ labels, auto = [] }: { labels: string[]; auto?: string[] }) {
  if (!labels.length && !auto.length) return <span className="faint">—</span>;
  return (
    <span className="tags">
      {labels.map((l) => (
        <span key={l} className="tag">
          {l}
        </span>
      ))}
      {auto.map((l) => (
        <span key={"a-" + l} className="tag auto" title="Detected automatically">
          {l}
        </span>
      ))}
    </span>
  );
}

/** Comma/space separated label entry, with suggestions from the fleet. */
export function LabelInput({
  value,
  onChange,
  suggestions = [],
  id,
  placeholder,
  normalize = (s) => s.toLowerCase(),
}: {
  value: string[];
  onChange: (v: string[]) => void;
  suggestions?: string[];
  id?: string;
  placeholder?: string;
  /** How typed values are cleaned up (labels: lower-case; secret names: upper-case). */
  normalize?: (s: string) => string;
}) {
  const [draft, setDraft] = useState("");
  const add = (raw: string) => {
    const parts = raw
      .split(/[\s,]+/)
      .map((s) => normalize(s.trim()))
      .filter(Boolean);
    if (!parts.length) return;
    onChange([...new Set([...value, ...parts])]);
    setDraft("");
  };
  const remaining = suggestions.filter((s) => !value.includes(s) && s.toLowerCase().includes(draft.toLowerCase())).slice(0, 8);
  return (
    <div className="labelinput">
      <div className="labelinput-box" onClick={() => document.getElementById(id ?? "")?.focus()}>
        {value.map((l) => (
          <span key={l} className="tag">
            {l}
            <button type="button" aria-label={`Remove ${l}`} onClick={() => onChange(value.filter((x) => x !== l))}>
              <X size={11} />
            </button>
          </span>
        ))}
        <input
          id={id}
          value={draft}
          placeholder={value.length ? "" : placeholder}
          onChange={(e) => {
            if (/[\s,]$/.test(e.target.value)) add(e.target.value);
            else setDraft(e.target.value);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              add(draft);
            } else if (e.key === "Backspace" && !draft && value.length) onChange(value.slice(0, -1));
          }}
          onBlur={() => add(draft)}
        />
      </div>
      {remaining.length > 0 && (
        <div className="labelinput-suggest">
          {remaining.map((s) => (
            <button type="button" key={s} className="tag" onMouseDown={(e) => { e.preventDefault(); add(s); }}>
              + {s}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

export function FieldError({ msg }: { msg?: string }) {
  return msg ? <span className="error">{msg}</span> : null;
}
