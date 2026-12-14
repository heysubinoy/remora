import { createContext, useContext, useEffect, useState } from "react";
import { NavLink, Outlet } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Boxes, GitBranch, LogOut, Server, Settings2 } from "lucide-react";
import { api, type Me } from "../lib/api";
import { startLive } from "../lib/live";

const MeContext = createContext<Me | null>(null);

export function useMe(): Me {
  const me = useContext(MeContext);
  if (!me) throw new Error("useMe outside Shell");
  return me;
}

/** Whether the signed-in token can perform actions of a scope. */
export function useCan() {
  const me = useMe();
  const rank = { read: 1, write: 2, admin: 3 } as const;
  return (need: "read" | "write" | "admin") => rank[me.scope] >= rank[need];
}

export function Shell({ me }: { me: Me }) {
  const qc = useQueryClient();
  const [live, setLive] = useState(false);
  useEffect(() => startLive(qc, setLive), [qc]);

  const { data: machines } = useQuery({ queryKey: ["machines"], queryFn: api.machines, refetchInterval: 30000 });
  const online = machines?.machines.filter((m) => m.online && !m.paused).length;
  const queued = machines?.queue.length ?? 0;

  return (
    <MeContext.Provider value={me}>
      <div className="shell">
        <a href="#main" className="skip">Skip to content</a>
        <nav className="rail" aria-label="Main">
          <div className="brand">
            <Mark />
            <span>Remora</span>
          </div>
          <ul>
            <li>
              <NavLink to="/" end>
                <Boxes /> Builds
              </NavLink>
            </li>
            <li>
              <NavLink to="/pipelines">
                <GitBranch /> Pipelines
              </NavLink>
            </li>
            <li>
              <NavLink to="/machines">
                <Server /> Machines
                {machines && (
                  <span className="rail-count mono" title={`${online} online${queued ? `, ${queued} job(s) waiting` : ""}`}>
                    {online}
                    {queued > 0 && <em> · {queued}q</em>}
                  </span>
                )}
              </NavLink>
            </li>
            <li>
              <NavLink to="/settings">
                <Settings2 /> Settings
              </NavLink>
            </li>
          </ul>
          <div className="rail-foot">
            <div className={`live ${live ? "on" : ""}`} role="status">
              <span className="live-dot" aria-hidden />
              {live ? "Live" : "Reconnecting…"}
            </div>
            <div className="whoami">
              <div className="truncate">
                <div className="truncate">{me.name}</div>
                <div className="faint mono">{me.scope}</div>
              </div>
              <button
                className="btn btn-ghost btn-icon"
                aria-label="Sign out"
                title="Sign out"
                onClick={async () => {
                  await api.logout();
                  window.location.href = "/login";
                }}
              >
                <LogOut />
              </button>
            </div>
          </div>
        </nav>
        <main id="main" className="main">
          <Outlet />
        </main>
      </div>
    </MeContext.Provider>
  );
}

/** The mark: a drafting stroke in ink with a vermilion pencil line. */
export function Mark({ size = 22 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 32 32" aria-hidden className="mark">
      <rect width="32" height="32" rx="7" fill="var(--c-ink)" />
      <path d="M8 21.5 13 11l5 10.5L23 11" fill="none" stroke="var(--c-marker)" strokeWidth="2.6" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}
