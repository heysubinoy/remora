// Live updates: one EventSource for the whole app. Server events name what
// changed; we invalidate exactly those queries and let React Query refetch.
import { useEffect, useState } from "react";
import type { QueryClient } from "@tanstack/react-query";

interface ChangeEvent {
  type: "build" | "job" | "machine" | "pipeline";
  pipelineId?: string;
  buildId?: string;
  jobId?: string;
  machineId?: string;
}

type Listener = (e: ChangeEvent) => void;
const listeners = new Set<Listener>();

/** Subscribe to raw change events (e.g. "a machine just joined"). */
export function useChangeEvents(fn: Listener) {
  useEffect(() => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  }, [fn]);
}

export function startLive(qc: QueryClient, onStatus: (connected: boolean) => void): () => void {
  let es: EventSource | null = null;
  let retry = 1000;
  let closed = false;
  let timer: number | undefined;
  // Coalesce bursts (a build finishing touches many rows) into one refetch.
  const pending = new Set<string>();
  let flush: number | undefined;
  const invalidate = (key: string) => {
    pending.add(key);
    if (flush) return;
    flush = window.setTimeout(() => {
      flush = undefined;
      for (const k of pending) qc.invalidateQueries({ queryKey: JSON.parse(k) });
      pending.clear();
    }, 150);
  };

  const connect = () => {
    es = new EventSource("/api/v1/events", { withCredentials: true });
    es.addEventListener("hello", () => {
      retry = 1000;
      onStatus(true);
    });
    es.addEventListener("change", (msg) => {
      const e = JSON.parse((msg as MessageEvent).data) as ChangeEvent;
      listeners.forEach((l) => l(e));
      switch (e.type) {
        case "build":
        case "job":
          invalidate(JSON.stringify(["builds"]));
          invalidate(JSON.stringify(["pipelines"]));
          if (e.buildId) invalidate(JSON.stringify(["build", e.buildId]));
          if (e.type === "job") invalidate(JSON.stringify(["machines"]));
          break;
        case "machine":
          invalidate(JSON.stringify(["machines"]));
          break;
        case "pipeline":
          invalidate(JSON.stringify(["pipelines"]));
          if (e.pipelineId) invalidate(JSON.stringify(["pipeline", e.pipelineId]));
          if (e.pipelineId) invalidate(JSON.stringify(["webhook", e.pipelineId]));
          if (e.pipelineId) invalidate(JSON.stringify(["secrets", e.pipelineId]));
          break;
      }
    });
    es.onerror = () => {
      onStatus(false);
      es?.close();
      if (closed) return;
      timer = window.setTimeout(connect, retry);
      retry = Math.min(retry * 2, 15000);
    };
  };
  connect();
  return () => {
    closed = true;
    es?.close();
    window.clearTimeout(timer);
  };
}

/** Re-render every `ms` (for live durations and relative times). */
export function useTick(ms: number, enabled = true) {
  const [, set] = useState(0);
  useEffect(() => {
    if (!enabled) return;
    const id = window.setInterval(() => set((n) => n + 1), ms);
    return () => window.clearInterval(id);
  }, [ms, enabled]);
}
