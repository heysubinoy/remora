import { lazy, StrictMode, Suspense, useEffect, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { createBrowserRouter, Navigate, RouterProvider, useLocation, useNavigate } from "react-router";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";

import "@fontsource/instrument-sans/400.css";
import "@fontsource/instrument-sans/500.css";
import "@fontsource/instrument-sans/600.css";
import "@fontsource/commit-mono/400.css";
import "@fontsource/commit-mono/700.css";
import "@xyflow/react/dist/base.css";
import "./styles/tokens.css";
import "./styles/base.css";
import "./styles/app.css";

import { api, ApiError } from "./lib/api";
import { Shell } from "./components/Shell";
import { Login } from "./pages/Login";
import { Builds } from "./pages/Builds";
const BuildDetail = lazy(() => import("./pages/BuildDetail").then((m) => ({ default: m.BuildDetail })));
import { Pipelines } from "./pages/Pipelines";
import { NewPipeline } from "./pages/NewPipeline";
import { PipelineLayout, PipelineBuilds, PipelineSettings } from "./pages/Pipeline";
const PipelineEditor = lazy(() => import("./pages/PipelineEditor").then((m) => ({ default: m.PipelineEditor })));
import { Machines } from "./pages/Machines";
import { Settings } from "./pages/Settings";
import { NotFound } from "./pages/NotFound";

const qc = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 5000,
      retry: (n, err) => !(err instanceof ApiError && err.status >= 400 && err.status < 500) && n < 2,
      refetchOnWindowFocus: true,
    },
  },
});

/** Gate: resolves the signed-in token, then renders the app shell. */
function Authed() {
  const loc = useLocation();
  const nav = useNavigate();
  const me = useQuery({ queryKey: ["me"], queryFn: api.me, retry: false, staleTime: 60000 });
  useEffect(() => {
    const onUnauthorized = () => nav(`/login?next=${encodeURIComponent(loc.pathname)}`, { replace: true });
    window.addEventListener("remora:unauthorized", onUnauthorized);
    return () => window.removeEventListener("remora:unauthorized", onUnauthorized);
  }, [nav, loc.pathname]);

  if (me.isPending) return <div className="boot" aria-busy="true" />;
  if (me.error) {
    if (me.error instanceof ApiError && me.error.status === 401) return <Navigate to={`/login?next=${encodeURIComponent(loc.pathname)}`} replace />;
    return (
      <div className="boot-error">
        <h2>Remora isn't responding</h2>
        <p className="muted">{me.error.message}</p>
        <button className="btn btn-secondary" onClick={() => me.refetch()}>
          Try again
        </button>
      </div>
    );
  }
  return <Shell me={me.data} />;
}

/** Graph + editor code (React Flow, CodeMirror) loads only when needed. */
function Lazy({ children }: { children: ReactNode }) {
  return <Suspense fallback={<div className="editor-skel" aria-busy="true"><span className="skel" /></div>}>{children}</Suspense>;
}

const router = createBrowserRouter([
  { path: "/login", element: <Login /> },
  {
    path: "/",
    element: <Authed />,
    children: [
      { index: true, element: <Builds /> },
      { path: "builds/:id", element: <Lazy><BuildDetail /></Lazy> },
      { path: "pipelines", element: <Pipelines /> },
      { path: "pipelines/new", element: <NewPipeline /> },
      {
        path: "pipelines/:slug",
        element: <PipelineLayout />,
        children: [
          { index: true, element: <PipelineBuilds /> },
          { path: "editor", element: <Lazy><PipelineEditor /></Lazy> },
          { path: "settings", element: <PipelineSettings /> },
        ],
      },
      { path: "machines", element: <Machines /> },
      { path: "machines/new", element: <Machines adding /> },
      { path: "settings", element: <Settings /> },
      { path: "*", element: <NotFound /> },
    ],
  },
]);

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  </StrictMode>,
);
