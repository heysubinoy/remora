import { useEffect, useState } from "react";
import { ArrowDown, ArrowUp, Plus, Trash2, X } from "lucide-react";
import type { JobModel, EditResult } from "./model";
import * as M from "./model";
import { LabelInput } from "../components/ui";

interface Props {
  job: JobModel;
  text: string;
  apply: (r: EditResult) => void;
  onClose: () => void;
  onRenamed: (key: string) => void;
  labelSuggestions: string[];
  secretNames: string[];
  readOnly: boolean;
}

/** Edits one job. Every change is a YAML edit — the file is the model. */
export function Inspector({ job, text, apply, onClose, onRenamed, labelSuggestions, secretNames, readOnly }: Props) {
  const [key, setKey] = useState(job.key);
  const [keyError, setKeyError] = useState<string | null>(null);
  useEffect(() => {
    setKey(job.key);
    setKeyError(null);
  }, [job.key]);

  const commitKey = () => {
    const k = key.trim();
    if (k === job.key) return;
    const r = M.renameJob(text, job.key, k);
    if ("error" in r) {
      setKeyError(r.error);
      return;
    }
    setKeyError(null);
    apply(r);
    onRenamed(k);
  };

  return (
    <aside className="inspector" aria-label={`Edit job ${job.key}`}>
      <div className="inspector-head">
        <span className="caps">Job</span>
        <button className="btn btn-ghost btn-icon" onClick={onClose} aria-label="Close inspector">
          <X />
        </button>
      </div>
      <fieldset disabled={readOnly} className="inspector-body">
        <div className="field">
          <label htmlFor="i-key">Key</label>
          <input
            id="i-key"
            className="input mono"
            value={key}
            onChange={(e) => setKey(e.target.value)}
            onBlur={commitKey}
            onKeyDown={(e) => e.key === "Enter" && commitKey()}
            aria-invalid={!!keyError}
            spellCheck={false}
          />
          {keyError ? <span className="error">{keyError}</span> : <span className="hint">Used in <code>needs</code>. Renaming updates references.</span>}
        </div>
        <div className="field">
          <label htmlFor="i-name">Display name</label>
          <input id="i-name" className="input" value={job.name ?? ""} placeholder={job.key} onChange={(e) => apply(M.setField(text, job.key, "name", e.target.value))} />
        </div>
        <div className="field">
          <label htmlFor="i-runs">Runs on</label>
          <LabelInput id="i-runs" value={job.runsOn} onChange={(v) => apply(M.setRunsOn(text, job.key, v))} suggestions={labelSuggestions} placeholder="any machine" />
          <span className="hint">A machine needs every label. Suggestions come from your fleet.</span>
        </div>
        <div className="field">
          <label htmlFor="i-image">Container image</label>
          <input id="i-image" className="input mono" value={job.image ?? ""} placeholder="none — run on the host" onChange={(e) => apply(M.setField(text, job.key, "image", e.target.value))} spellCheck={false} />
        </div>
        <div className="field">
          <label htmlFor="i-secrets">Secrets</label>
          <LabelInput
            id="i-secrets"
            value={job.secrets}
            onChange={(v) => apply(M.setSecrets(text, job.key, v))}
            suggestions={secretNames}
            normalize={(s) => s.toUpperCase().replace(/-/g, "_")}
            placeholder="none"
          />
          <span className="hint">Exposed to this job as environment variables, masked in logs. Values live in the pipeline's Settings.</span>
        </div>
        <div className="form-row">
          <div className="field">
            <label htmlFor="i-timeout">Timeout</label>
            <input id="i-timeout" className="input mono" value={job.timeout ?? ""} placeholder="1h" onChange={(e) => apply(M.setField(text, job.key, "timeout", e.target.value))} />
          </div>
          <div className="field">
            <span className="field-label">Approval</span>
            <label className="check" style={{ minHeight: 34 }}>
              <input type="checkbox" checked={job.approval} onChange={(e) => apply(M.setApproval(text, job.key, e.target.checked))} /> Required
            </label>
          </div>
        </div>
        <div className="field">
          <label htmlFor="i-if">Run only if</label>
          <input id="i-if" className="input mono" value={job.if ?? ""} placeholder={'branch == "main"'} onChange={(e) => apply(M.setField(text, job.key, "if", e.target.value))} spellCheck={false} />
        </div>

        <div className="steps-edit">
          <div className="steps-head">
            <span className="field-label">Steps</span>
            <button type="button" className="btn btn-ghost btn-sm" onClick={() => apply(M.addStep(text, job.key))}>
              <Plus /> Add step
            </button>
          </div>
          <ol>
            {job.steps.map((s, i) => (
              <li key={i} className="step-edit">
                <div className="step-edit-top">
                  <span className="mono faint step-n">{i + 1}</span>
                  <input className="input" aria-label={`Step ${i + 1} name`} value={s.name ?? ""} placeholder="Unnamed step" onChange={(e) => apply(M.updateStep(text, job.key, i, { ...s, name: e.target.value }))} />
                  <button type="button" className="btn btn-ghost btn-icon" aria-label="Move up" disabled={i === 0} onClick={() => apply(M.moveStep(text, job.key, i, -1))}>
                    <ArrowUp />
                  </button>
                  <button type="button" className="btn btn-ghost btn-icon" aria-label="Move down" disabled={i === job.steps.length - 1} onClick={() => apply(M.moveStep(text, job.key, i, 1))}>
                    <ArrowDown />
                  </button>
                  <button type="button" className="btn btn-ghost btn-icon" aria-label="Remove step" disabled={job.steps.length <= 1} onClick={() => apply(M.removeStep(text, job.key, i))}>
                    <Trash2 />
                  </button>
                </div>
                <textarea className="textarea mono" aria-label={`Step ${i + 1} command`} rows={Math.min(8, Math.max(2, s.run.split("\n").length))} value={s.run} spellCheck={false} onChange={(e) => apply(M.updateStep(text, job.key, i, { ...s, run: e.target.value }))} />
              </li>
            ))}
          </ol>
        </div>

        <button type="button" className="btn btn-danger" onClick={() => { apply(M.removeJob(text, job.key)); onClose(); }}>
          <Trash2 /> Delete job
        </button>
      </fieldset>
    </aside>
  );
}
