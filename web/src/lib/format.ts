export function shortSha(sha: string): string {
  return sha ? sha.slice(0, 7) : "—";
}

/** "1m 04s", "12s", "2h 05m" */
export function formatDuration(ms: number): string {
  if (!isFinite(ms) || ms < 0) return "—";
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h ${String(m % 60).padStart(2, "0")}m`;
}

export function duration(start?: string, end?: string): string {
  if (!start) return "—";
  const a = Date.parse(start);
  const b = end ? Date.parse(end) : Date.now();
  return formatDuration(b - a);
}

const rtf = new Intl.RelativeTimeFormat("en", { numeric: "auto", style: "narrow" });

/** "3m ago", "yesterday", or a date for older times. */
export function relative(iso?: string): string {
  if (!iso) return "never";
  const diff = (Date.parse(iso) - Date.now()) / 1000;
  const abs = Math.abs(diff);
  if (abs < 10) return "just now";
  if (abs < 60) return rtf.format(Math.round(diff), "second");
  if (abs < 3600) return rtf.format(Math.round(diff / 60), "minute");
  if (abs < 86400) return rtf.format(Math.round(diff / 3600), "hour");
  if (abs < 7 * 86400) return rtf.format(Math.round(diff / 86400), "day");
  return new Date(iso).toLocaleDateString(undefined, { month: "short", day: "numeric", year: abs > 300 * 86400 ? "numeric" : undefined });
}

export function absolute(iso?: string): string {
  return iso ? new Date(iso).toLocaleString() : "";
}

export function triggerLabel(trigger: string, actor: string): string {
  const who = actor || "someone";
  switch (trigger) {
    case "push":
      return `pushed by ${who}`;
    case "pull_request":
      return `pull request by ${who}`;
    case "retry":
      return `retried by ${who}`;
    case "mcp":
      return `started by ${who} via MCP`;
    case "api":
      return `started by ${who} via API`;
    default:
      return `started by ${who}`;
  }
}

/** Repo URL without protocol noise: "github.com/acme/api". */
export function prettyRepo(url: string): string {
  return url
    .replace(/^https?:\/\//, "")
    .replace(/^git@([^:]+):/, "$1/")
    .replace(/\.git$/, "");
}
