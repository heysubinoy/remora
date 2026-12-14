// The pipeline editor's model. The YAML text is the single source of truth:
// the graph is derived from it, and every graph edit is applied to a parsed
// yaml Document (which keeps comments and formatting) and re-serialised.
import { Document, isMap, isScalar, isSeq, parseDocument, Scalar, YAMLMap, YAMLSeq, Pair } from "yaml";

export interface StepModel {
  name?: string;
  run: string;
}

export interface JobModel {
  key: string;
  name?: string;
  needs: string[];
  runsOn: string[];
  secrets: string[];
  image?: string;
  if?: string;
  timeout?: string;
  approval: boolean;
  steps: StepModel[];
  /** Character offsets of the whole job (key through value) in the text. */
  from: number;
  to: number;
}

export interface Model {
  /** False when the YAML can't be parsed into jobs (syntax error). */
  ok: boolean;
  syntaxError?: { message: string; line: number };
  jobs: JobModel[];
}

const KEY_RE = /^[a-z0-9][a-z0-9_-]{0,62}$/;

export function isValidKey(k: string) {
  return KEY_RE.test(k);
}

function parse(text: string): Document.Parsed {
  return parseDocument(text, { keepSourceTokens: false, prettyErrors: true });
}

function strList(n: unknown): string[] {
  if (isScalar(n)) return n.value == null || n.value === "" ? [] : [String(n.value)];
  if (isSeq(n)) return n.items.filter(isScalar).map((s) => String(s.value));
  return [];
}

function str(n: unknown): string | undefined {
  return isScalar(n) && n.value != null ? String(n.value) : undefined;
}

export function readModel(text: string): Model {
  const doc = parse(text);
  if (doc.errors.length > 0) {
    const e = doc.errors[0];
    return { ok: false, jobs: [], syntaxError: { message: e.message.split("\n")[0], line: (e.linePos?.[0]?.line ?? 1) } };
  }
  const jobsNode = isMap(doc.contents) ? doc.contents.get("jobs", true) : undefined;
  if (!isMap(jobsNode)) return { ok: true, jobs: [] };
  const jobs: JobModel[] = [];
  for (const pair of jobsNode.items) {
    if (!isScalar(pair.key)) continue;
    const key = String(pair.key.value);
    const v = pair.value;
    const keyRange = pair.key.range;
    const valRange = (v as { range?: [number, number, number] } | null)?.range;
    const from = keyRange?.[0] ?? 0;
    const to = valRange?.[1] ?? keyRange?.[1] ?? from;
    const j: JobModel = { key, needs: [], runsOn: [], secrets: [], approval: false, steps: [], from, to };
    if (isMap(v)) {
      j.name = str(v.get("name", true));
      j.needs = strList(v.get("needs", true));
      j.runsOn = strList(v.get("runs-on", true));
      j.secrets = strList(v.get("secrets", true));
      j.image = str(v.get("image", true));
      j.if = str(v.get("if", true));
      j.timeout = str(v.get("timeout", true));
      j.approval = str(v.get("approval", true)) === "required";
      const steps = v.get("steps", true);
      if (isSeq(steps)) {
        for (const s of steps.items) {
          if (isScalar(s)) j.steps.push({ run: String(s.value ?? "") });
          else if (isMap(s)) j.steps.push({ name: str(s.get("name", true)), run: str(s.get("run", true)) ?? "" });
        }
      }
    }
    jobs.push(j);
  }
  return { ok: true, jobs };
}

// ---------- edits ----------

/** Result of an edit: new text, or an error to show without changing anything. */
export type EditResult = { text: string } | { error: string };

function edit(text: string, fn: (doc: Document.Parsed, jobs: YAMLMap) => string | void): EditResult {
  const doc = parse(text);
  if (doc.errors.length) return { error: "Fix the YAML syntax error first — the graph is paused until the file parses." };
  if (!isMap(doc.contents)) doc.contents = doc.createNode({ version: 1, jobs: {} }) as never;
  const root = doc.contents as YAMLMap;
  const existing: unknown = root.get("jobs", true);
  let jobs: YAMLMap;
  if (isMap(existing)) jobs = existing;
  else {
    jobs = doc.createNode({}) as YAMLMap;
    root.set("jobs", jobs);
  }
  const err = fn(doc, jobs);
  if (err) return { error: err };
  return { text: doc.toString({ lineWidth: 0, flowCollectionPadding: true }) };
}

function jobMap(doc: Document, jobs: YAMLMap, key: string): YAMLMap | undefined {
  const v: unknown = jobs.get(key, true);
  if (v == null) return undefined;
  if (isMap(v)) return v;
  const m = doc.createNode({}) as YAMLMap;
  jobs.set(key, m);
  return m;
}

/** A short list as a flow sequence: needs: [lint, test] */
function flowList(doc: Document, items: string[]): YAMLSeq {
  const seq = doc.createNode(items) as YAMLSeq;
  seq.flow = true;
  return seq;
}

export function uniqueKey(model: Model, base = "job"): string {
  const taken = new Set(model.jobs.map((j) => j.key));
  if (!taken.has(base)) return base;
  for (let i = 2; ; i++) if (!taken.has(`${base}-${i}`)) return `${base}-${i}`;
}

export function addJob(text: string, key: string, needs: string[] = []): EditResult {
  return edit(text, (doc, jobs) => {
    if (jobs.has(key)) return `A job named "${key}" already exists`;
    const node: Record<string, unknown> = {};
    if (needs.length) node.needs = needs;
    node.steps = [{ name: "Describe this step", run: 'echo "hello from ' + key + '"' }];
    const n = doc.createNode(node) as YAMLMap;
    const ns = n.get("needs", true);
    if (isSeq(ns)) ns.flow = true;
    jobs.add(new Pair(new Scalar(key), n));
  });
}

export function removeJob(text: string, key: string): EditResult {
  return edit(text, (doc, jobs) => {
    if (!jobs.has(key)) return `No job named "${key}"`;
    jobs.delete(key);
    // Drop references from other jobs' needs.
    for (const p of jobs.items) {
      if (!isMap(p.value)) continue;
      const needs = strList(p.value.get("needs", true));
      if (needs.includes(key)) setList(doc, p.value, "needs", needs.filter((n) => n !== key));
    }
  });
}

function setList(doc: Document, m: YAMLMap, field: string, items: string[]) {
  if (items.length === 0) m.delete(field);
  else if (items.length === 1 && isScalar(m.get(field, true))) m.set(field, items[0]);
  else m.set(field, flowList(doc, items));
}

/** Make `job` depend on `need` (an edge need → job in the graph). */
export function addNeed(text: string, job: string, need: string): EditResult {
  if (job === need) return { error: "A job can't depend on itself" };
  const model = readModel(text);
  if (wouldCycle(model, job, need)) return { error: `That would create a cycle: "${need}" already depends on "${job}"` };
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    const needs = strList(m.get("needs", true));
    if (needs.includes(need)) return;
    // Put `needs` near the top of the job, where people expect it.
    if (!m.has("needs")) {
      const idx = m.items.findIndex((p) => isScalar(p.key) && !["name", "runs-on"].includes(String(p.key.value)));
      const pair = new Pair(new Scalar("needs"), flowList(doc, [need]));
      if (idx < 0) m.items.push(pair);
      else m.items.splice(idx, 0, pair);
      return;
    }
    setList(doc, m, "needs", [...needs, need]);
  });
}

export function removeNeed(text: string, job: string, need: string): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    setList(doc, m, "needs", strList(m.get("needs", true)).filter((n) => n !== need));
  });
}

export function wouldCycle(model: Model, job: string, need: string): boolean {
  // Adding need → job creates a cycle if job is already reachable from need's ancestors... i.e. need depends (transitively) on job.
  const needs = new Map(model.jobs.map((j) => [j.key, j.needs]));
  const seen = new Set<string>();
  const stack = [need];
  while (stack.length) {
    const k = stack.pop()!;
    if (k === job) return true;
    if (seen.has(k)) continue;
    seen.add(k);
    stack.push(...(needs.get(k) ?? []));
  }
  return false;
}

export function renameJob(text: string, from: string, to: string): EditResult {
  if (from === to) return { text };
  if (!isValidKey(to)) return { error: "Use lowercase letters, digits, - or _ (max 63)" };
  return edit(text, (doc, jobs) => {
    if (jobs.has(to)) return `A job named "${to}" already exists`;
    const pair = jobs.items.find((p) => isScalar(p.key) && String(p.key.value) === from);
    if (!pair) return `No job named "${from}"`;
    const k = pair.key as Scalar;
    k.value = to;
    for (const p of jobs.items) {
      if (!isMap(p.value)) continue;
      const needs = strList(p.value.get("needs", true));
      if (needs.includes(from)) setList(doc, p.value, "needs", needs.map((n) => (n === from ? to : n)));
    }
  });
}

type Field = "name" | "image" | "if" | "timeout";

/** Set or clear a scalar field on a job. */
export function setField(text: string, job: string, field: Field, value: string): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    const v = value.trim();
    if (!v) m.delete(field);
    else m.set(field, field === "if" ? doc.createNode(v) : v);
  });
}

export function setRunsOn(text: string, job: string, labels: string[]): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    if (labels.length === 0) m.delete("runs-on");
    else if (labels.length === 1) m.set("runs-on", labels[0]);
    else m.set("runs-on", flowList(doc, labels));
  });
}

export function setSecrets(text: string, job: string, names: string[]): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    if (names.length === 0) m.delete("secrets");
    else m.set("secrets", flowList(doc, names));
  });
}

export function setApproval(text: string, job: string, on: boolean): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    if (on) m.set("approval", "required");
    else m.delete("approval");
  });
}

function stepNode(doc: Document, s: StepModel) {
  const node = doc.createNode(s.name ? { name: s.name, run: s.run } : { run: s.run }) as YAMLMap;
  if (s.run.includes("\n")) {
    const run = node.get("run", true) as Scalar;
    run.type = Scalar.BLOCK_LITERAL;
  }
  return node;
}

function stepsSeq(doc: Document, m: YAMLMap): YAMLSeq {
  const cur: unknown = m.get("steps", true);
  let s: YAMLSeq;
  if (isSeq(cur)) s = cur;
  else {
    s = doc.createNode([]) as YAMLSeq;
    m.set("steps", s);
  }
  s.flow = false; // editing steps in the GUI turns `steps: [x]` into a block list
  return s;
}

export function updateStep(text: string, job: string, idx: number, step: StepModel): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    const seq = stepsSeq(doc, m);
    if (idx < 0 || idx >= seq.items.length) return "Step not found";
    const cur = seq.items[idx];
    // Keep the shorthand form (`- make test`) when there's no name.
    if (isScalar(cur) && !step.name && !step.run.includes("\n")) {
      cur.value = step.run;
      return;
    }
    if (isMap(cur)) {
      if (step.name) cur.set("name", step.name);
      else cur.delete("name");
      const run = doc.createNode(step.run) as Scalar;
      if (step.run.includes("\n")) run.type = Scalar.BLOCK_LITERAL;
      cur.set("run", run);
      return;
    }
    seq.items[idx] = stepNode(doc, step);
  });
}

export function addStep(text: string, job: string): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    stepsSeq(doc, m).items.push(stepNode(doc, { name: "New step", run: "echo done" }));
  });
}

export function removeStep(text: string, job: string, idx: number): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    const seq = stepsSeq(doc, m);
    if (seq.items.length <= 1) return "A job needs at least one step";
    seq.items.splice(idx, 1);
  });
}

export function moveStep(text: string, job: string, idx: number, dir: -1 | 1): EditResult {
  return edit(text, (doc, jobs) => {
    const m = jobMap(doc, jobs, job);
    if (!m) return `No job named "${job}"`;
    const seq = stepsSeq(doc, m);
    const j = idx + dir;
    if (j < 0 || j >= seq.items.length) return;
    [seq.items[idx], seq.items[j]] = [seq.items[j], seq.items[idx]];
  });
}

/** Lines (1-based, inclusive) that differ between two texts — for the flash. */
export function changedLines(before: string, after: string): { from: number; to: number } | null {
  const a = before.split("\n");
  const b = after.split("\n");
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  if (start === a.length && start === b.length) return null;
  let endA = a.length - 1;
  let endB = b.length - 1;
  while (endA >= start && endB >= start && a[endA] === b[endB]) {
    endA--;
    endB--;
  }
  if (endB < start) return { from: Math.max(1, start), to: Math.max(1, start) }; // pure deletion
  return { from: start + 1, to: endB + 1 };
}
