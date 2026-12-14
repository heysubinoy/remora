// Typed client for the Remora API. Shapes mirror internal/store/models.go.

export type BuildStatus = "queued" | "running" | "blocked" | "success" | "failed" | "cancelled";
export type JobStatus = "waiting" | "blocked" | "queued" | "running" | "success" | "failed" | "cancelled" | "skipped";
export type StepStatus = "pending" | "running" | "success" | "failed" | "skipped" | "cancelled";
export type Scope = "read" | "write" | "admin";

export interface StepRun {
  index: number;
  name: string;
  status: StepStatus;
  exitCode?: number;
  startedAt?: string;
  finishedAt?: string;
}

export interface Job {
  id: string;
  buildId: string;
  key: string;
  name: string;
  seq: number;
  status: JobStatus;
  needs: string[];
  runsOn: string[];
  image?: string;
  timeoutSecs: number;
  if?: string;
  approval: boolean;
  approvedBy?: string;
  machineId?: string;
  machineName?: string;
  exitCode?: number;
  error?: string;
  cancelRequested?: boolean;
  queuedAt?: string;
  startedAt?: string;
  finishedAt?: string;
  steps: StepRun[];
}

export interface Build {
  id: string;
  pipelineId: string;
  pipeline: string;
  number: number;
  status: BuildStatus;
  trigger: string;
  actor: string;
  branch: string;
  sha: string;
  message: string;
  author: string;
  error?: string;
  createdAt: string;
  startedAt?: string;
  finishedAt?: string;
  jobs: Job[];
  yaml?: string;
  pr?: number;
  baseBranch?: string;
  untrusted?: boolean;
}

export interface Pipeline {
  id: string;
  slug: string;
  name: string;
  repoUrl: string;
  hasRepoToken: boolean;
  hasWebhook: boolean;
  reportStatus: boolean;
  branch: string;
  path: string;
  lastSha: string;
  createdAt: string;
  updatedAt: string;
}

export interface PipelineSummary extends Pipeline {
  lastBuild?: Build;
  history: { id: string; number: number; status: BuildStatus }[];
}

export interface RunningRef {
  jobId: string;
  jobName: string;
  buildId: string;
  pipeline: string;
  number: number;
}

export interface Machine {
  id: string;
  name: string;
  kind: "agent" | "ssh";
  labels: string[];
  autoLabels: string[];
  os: string;
  arch: string;
  hostname: string;
  version: string;
  concurrency: number;
  paused: boolean;
  lastSeenAt?: string;
  createdAt: string;
  sshHost?: string;
  sshPort?: number;
  sshUser?: string;
  sshHostKey?: string;
  online: boolean;
  running: RunningRef[];
}

export interface QueuedJob {
  jobId: string;
  jobName: string;
  buildId: string;
  runsOn: string[];
  since?: string;
  eligibleMachines: number;
}

export interface Problem {
  line: number;
  column: number;
  path: string;
  message: string;
  severity: "error" | "warning";
}

export interface ParsedJob {
  key: string;
  name?: string;
  runsOn?: string[];
  needs?: string[];
  image?: string;
  if?: string;
  approval?: boolean;
  steps: { name?: string; run: string }[];
  line: number;
  endLine: number;
}

export interface Analysis {
  problems: Problem[];
  pipeline?: { version: number; name?: string; jobs: ParsedJob[] };
}

export interface Commit {
  sha: string;
  message: string;
  author: string;
}

export interface PipelineFile {
  path: string;
  exists: boolean;
  content: string;
  commit: Commit;
  analysis: Analysis;
}

export interface APIToken {
  id: string;
  name: string;
  scope: Scope;
  createdAt: string;
  lastUsedAt?: string;
}

export interface Me {
  name: string;
  scope: Scope;
  tokenId: string;
}

export interface SSHProbe {
  fingerprint: string;
  keyType: string;
  os: string;
  arch: string;
  hostname: string;
  autoLabels: string[];
}

/** Error from the API, with optional field-level messages and pipeline problems. */
export class ApiError extends Error {
  status: number;
  fields: Record<string, string>;
  problems: Problem[];
  constructor(status: number, message: string, fields: Record<string, string> = {}, problems: Problem[] = []) {
    super(message);
    this.status = status;
    this.fields = fields;
    this.problems = problems;
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      credentials: "same-origin",
      headers: body !== undefined ? { "Content-Type": "application/json" } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError(0, "Can't reach the Remora server. Check that it's running and your network is up.");
  }
  if (res.status === 204) return undefined as T;
  const text = await res.text();
  let data: unknown = undefined;
  try {
    data = text ? JSON.parse(text) : undefined;
  } catch {
    /* non-JSON body */
  }
  if (!res.ok) {
    const d = (data ?? {}) as { error?: string; fields?: Record<string, string>; problems?: Problem[] };
    if (res.status === 401 && !path.endsWith("/session")) window.dispatchEvent(new Event("remora:unauthorized"));
    throw new ApiError(res.status, d.error ?? (text || res.statusText), d.fields ?? {}, d.problems ?? []);
  }
  return data as T;
}

export const api = {
  get: <T>(p: string) => request<T>("GET", p),
  post: <T>(p: string, body?: unknown) => request<T>("POST", p, body ?? {}),
  put: <T>(p: string, body: unknown) => request<T>("PUT", p, body),
  patch: <T>(p: string, body: unknown) => request<T>("PATCH", p, body),
  del: <T>(p: string) => request<T>("DELETE", p),

  login: (token: string) => request<{ name: string; scope: Scope }>("POST", "/api/v1/session", { token }),
  logout: () => request<void>("DELETE", "/api/v1/session"),
  me: () => request<Me>("GET", "/api/v1/me"),

  pipelines: () => request<{ pipelines: PipelineSummary[] }>("GET", "/api/v1/pipelines"),
  pipeline: (id: string) => request<Pipeline>("GET", `/api/v1/pipelines/${id}`),
  pipelineFile: (id: string) => request<PipelineFile>("GET", `/api/v1/pipelines/${id}/file`),
  validate: (content: string, pipeline?: string) => request<Analysis>("POST", "/api/v1/validate", { content, pipeline }),

  builds: (q: { pipeline?: string; status?: string; limit?: number; before?: number } = {}) => {
    const p = new URLSearchParams();
    Object.entries(q).forEach(([k, v]) => v !== undefined && v !== "" && p.set(k, String(v)));
    return request<{ builds: Build[]; next?: number }>("GET", `/api/v1/builds?${p}`);
  },
  build: (id: string) => request<Build>("GET", `/api/v1/builds/${id}`),
  trigger: (pipelineId: string) => request<Build>("POST", `/api/v1/pipelines/${pipelineId}/builds`, {}),

  machines: () => request<{ machines: Machine[]; queue: QueuedJob[] }>("GET", "/api/v1/machines"),
  tokens: () => request<{ tokens: APIToken[] }>("GET", "/api/v1/tokens"),
};

export interface WebhookInfo {
  enabled: boolean;
  url: string;
  secret?: string;
  forge: { kind: "github" | "gitlab"; host: string; repo: string } | null;
  setupUrl?: string;
  reportStatus: boolean;
  hasRepoToken: boolean;
  lastReceived?: { at: string; event: string; status: number; result: string };
  lastStatus?: { at: string; build: number; state: string; error?: string };
}

export interface Secret {
  name: string;
  updatedAt: string;
  updatedBy: string;
}
