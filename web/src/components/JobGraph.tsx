import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ReactFlow, ReactFlowProvider, Handle, Position, BaseEdge, EdgeLabelRenderer, getSmoothStepPath, useReactFlow, applyNodeChanges, useUpdateNodeInternals,
  type Node, type Edge, type NodeProps, type EdgeProps, type Connection, type NodeChange,
} from "@xyflow/react";
import dagre from "@dagrejs/dagre";
import { Hand, Box, GitFork, X } from "lucide-react";
import type { JobStatus } from "../lib/api";
import { StatusIcon, statusWord } from "./ui";

export interface GraphJob {
  key: string;
  name?: string;
  needs: string[];
  runsOn?: string[];
  image?: string;
  if?: string;
  approval?: boolean;
  stepCount?: number;
  status?: JobStatus;
  machine?: string;
  duration?: string;
}

interface Props {
  jobs: GraphJob[];
  selected?: string | null;
  linked?: string | null; // highlighted from the YAML cursor
  hovered?: string | null;
  onSelect?: (key: string | null) => void;
  onHover?: (key: string | null) => void;
  editable?: boolean;
  onConnect?: (need: string, job: string) => void;
  onRemoveEdge?: (need: string, job: string) => void;
  compact?: boolean;
  frozen?: boolean;
}

const NODE_W = 212;
const NODE_H_FULL = 74;
const NODE_H_COMPACT = 52;

function layout(jobs: GraphJob[], compact: boolean, dir: "LR" | "TB") {
  const g = new dagre.graphlib.Graph();
  g.setGraph({ rankdir: dir, nodesep: compact ? 18 : 26, ranksep: dir === "TB" ? 40 : compact ? 56 : 72, marginx: 16, marginy: 16 });
  g.setDefaultEdgeLabel(() => ({}));
  const h = compact ? NODE_H_COMPACT : NODE_H_FULL;
  const keys = new Set(jobs.map((j) => j.key));
  jobs.forEach((j) => g.setNode(j.key, { width: NODE_W, height: h }));
  jobs.forEach((j) => j.needs.filter((n) => keys.has(n)).forEach((n) => g.setEdge(n, j.key)));
  dagre.layout(g);
  const pos: Record<string, { x: number; y: number }> = {};
  jobs.forEach((j) => {
    const n = g.node(j.key);
    pos[j.key] = { x: n.x - NODE_W / 2, y: n.y - h / 2 };
  });
  return pos;
}

type JobNodeData = GraphJob & { mark: "selected" | "linked" | "hovered" | null; editable: boolean; compact: boolean; vertical: boolean } & Record<string, unknown>;

const JobNode = memo(function JobNode({ data }: NodeProps<Node<JobNodeData>>) {
  const d = data;
  const title = d.name || d.key;
  return (
    <div className={`gnode ${d.mark ? `mark-${d.mark}` : ""} ${d.status ? `gs-${d.status}` : ""} ${d.compact ? "compact" : ""}`} aria-label={`${title}${d.status ? `, ${statusWord(d.status)}` : ""}`}>
      <Handle type="target" position={d.vertical ? Position.Top : Position.Left} isConnectable={d.editable} className={d.editable ? "h-edit" : "h-hidden"} />
      <div className="gnode-top">
        {d.status && <StatusIcon status={d.status} size={15} />}
        <span className="gnode-title truncate">{title}</span>
        {d.approval && <Hand size={13} className="gnode-flag" aria-label="Requires approval" />}
        {d.if && <GitFork size={13} className="gnode-flag" aria-label={`Runs if ${d.if}`} />}
      </div>
      {!d.compact && (
        <div className="gnode-meta">
          {d.name && d.name !== d.key && <span className="mono">{d.key}</span>}
          {d.image && (
            <span className="mono truncate" title={`Runs in ${d.image}`}>
              <Box size={11} aria-hidden /> {d.image}
            </span>
          )}
          {!d.image && d.runsOn && d.runsOn.length > 0 && <span className="mono truncate">on {d.runsOn.join(" + ")}</span>}
          {!d.image && (!d.runsOn || d.runsOn.length === 0) && d.stepCount !== undefined && <span>{d.stepCount} step{d.stepCount === 1 ? "" : "s"}</span>}
        </div>
      )}
      {d.compact && (d.machine || d.duration) && (
        <div className="gnode-meta">
          {d.machine && <span className="mono truncate">{d.machine}</span>}
          {d.duration && <span className="mono">{d.duration}</span>}
        </div>
      )}
      <Handle type="source" position={d.vertical ? Position.Bottom : Position.Right} isConnectable={d.editable} className={d.editable ? "h-edit" : "h-hidden"} />
    </div>
  );
});

type DepEdgeData = { onRemove?: () => void; active: boolean };

function DepEdge({ id, sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, selected, data }: EdgeProps<Edge<DepEdgeData>>) {
  const [path, lx, ly] = getSmoothStepPath({ sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, borderRadius: 10 });
  return (
    <>
      <BaseEdge id={id} path={path} className={`gedge ${selected ? "sel" : ""} ${data?.active ? "active" : ""}`} />
      {selected && data?.onRemove && (
        <EdgeLabelRenderer>
          <button
            className="gedge-remove nodrag nopan"
            style={{ transform: `translate(-50%, -50%) translate(${lx}px, ${ly}px)` }}
            onClick={data.onRemove}
            aria-label="Remove dependency"
            title="Remove dependency"
          >
            <X size={12} />
          </button>
        </EdgeLabelRenderer>
      )}
    </>
  );
}

const nodeTypes = { job: JobNode };
const edgeTypes = { dep: DepEdge };

function Graph(p: Props) {
  const compact = !!p.compact;
  const { fitView } = useReactFlow();
  const shape = p.jobs.map((j) => `${j.key}<${j.needs.join(",")}`).join("|");
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const [dir, setDir] = useState<"LR" | "TB">("LR");
  const pos = useMemo(() => layout(p.jobs, compact, dir), [shape, compact, dir]);
  const updateInternals = useUpdateNodeInternals();
  useEffect(() => {
    updateInternals(p.jobs.map((j) => j.key)); // handles moved sides
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dir]);

  const built: Node<JobNodeData>[] = p.jobs.map((j) => ({
    id: j.key,
    type: "job",
    position: pos[j.key] ?? { x: 0, y: 0 },
    data: {
      ...j,
      editable: !!p.editable,
      compact,
      vertical: dir === "TB",
      mark: p.selected === j.key ? "selected" : p.linked === j.key ? "linked" : p.hovered === j.key ? "hovered" : null,
    },
    draggable: false,
    selectable: true,
    connectable: !!p.editable,
  }));

  // Keep React Flow's measurements across re-renders. Rebuilding nodes from
  // props alone drops `measured`, which hides nodes for a frame and swallows
  // clicks that land mid-render.
  const [nodes, setNodes] = useState<Node<JobNodeData>[]>(built);
  const builtKey = JSON.stringify(built.map((n) => [n.id, n.position, n.data]));
  useEffect(() => {
    setNodes((prev) => built.map((n) => {
      const old = prev.find((o) => o.id === n.id);
      return old ? { ...old, ...n, measured: old.measured, width: old.width, height: old.height } : n;
    }));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [builtKey]);
  const onNodesChange = useCallback((changes: NodeChange<Node<JobNodeData>>[]) => {
    // Only dimension updates matter; selection is owned by the parent.
    setNodes((ns) => applyNodeChanges(changes.filter((c) => c.type === "dimensions"), ns));
  }, []);

  const keys = new Set(p.jobs.map((j) => j.key));
  const status = new Map(p.jobs.map((j) => [j.key, j.status]));
  const edges: Edge<DepEdgeData>[] = p.jobs.flatMap((j) =>
    j.needs
      .filter((n) => keys.has(n))
      .map((n) => ({
        id: `${n}->${j.key}`,
        source: n,
        target: j.key,
        type: "dep",
        selectable: !!p.editable,
        data: {
          active: status.get(j.key) === "running" || (status.get(n) === "success" && status.get(j.key) === "queued"),
          onRemove: p.editable && p.onRemoveEdge ? () => p.onRemoveEdge!(n, j.key) : undefined,
        },
      })),
  );

  // Refit when the graph's shape changes (jobs added/removed, edges changed)
  // and when its container resizes (inspector opening, window resize).
  const wrap = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const t = window.setTimeout(() => fitView({ padding: 0.18, duration: 200, maxZoom: 1, minZoom: 0.6 }), 30);
    return () => window.clearTimeout(t);
  }, [shape, dir, fitView]);
  useEffect(() => {
    const el = wrap.current;
    if (!el) return;
    let t: number | undefined;
    const ro = new ResizeObserver((entries) => {
      // Deep pipelines in a narrow pane read better top-to-bottom.
      const w = entries[0]?.contentRect.width ?? 0;
      if (!compact) setDir(w > 0 && w < 560 ? "TB" : "LR");
      window.clearTimeout(t);
      t = window.setTimeout(() => fitView({ padding: 0.18, duration: 150, maxZoom: 1, minZoom: 0.6 }), 60);
    });
    ro.observe(el);
    return () => {
      ro.disconnect();
      window.clearTimeout(t);
    };
  }, [fitView, compact]);

  const onConnect = useCallback(
    (c: Connection) => {
      if (c.source && c.target && p.onConnect) p.onConnect(c.source, c.target);
    },
    [p],
  );

  return (
    <div ref={wrap} style={{ width: "100%", height: "100%" }}>
    <ReactFlow
      nodes={nodes}
      onNodesChange={onNodesChange}
      edges={edges}
      nodeTypes={nodeTypes}
      edgeTypes={edgeTypes}
      onNodeClick={(_, n) => p.onSelect?.(n.id)}
      onPaneClick={() => p.onSelect?.(null)}
      onNodeMouseEnter={(_, n) => p.onHover?.(n.id)}
      onNodeMouseLeave={() => p.onHover?.(null)}
      onConnect={onConnect}
      onEdgesDelete={(es) => es.forEach((e) => p.onRemoveEdge?.(e.source, e.target))}
      deleteKeyCode={p.editable ? ["Backspace", "Delete"] : null}
      nodesDraggable={false}
      nodesConnectable={!!p.editable && !p.frozen}
      elementsSelectable
      fitView
      fitViewOptions={{ padding: 0.18, maxZoom: 1, minZoom: 0.6 }}
      minZoom={0.3}
      maxZoom={1.5}
      proOptions={{ hideAttribution: true }}
      panOnScroll
      zoomOnScroll={false}
      zoomOnPinch
      connectionLineStyle={{ stroke: "var(--c-marker)", strokeWidth: 2 }}
    />
    </div>
  );
}

export function JobGraph(p: Props) {
  return (
    <ReactFlowProvider>
      <Graph {...p} />
    </ReactFlowProvider>
  );
}
