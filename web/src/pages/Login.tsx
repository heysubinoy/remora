import { useState, type FormEvent } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "../lib/api";
import { Mark } from "../components/Shell";

export function Login() {
  const [token, setToken] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [params] = useSearchParams();
  const nav = useNavigate();
  const qc = useQueryClient();

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api.login(token);
      await qc.invalidateQueries({ queryKey: ["me"] });
      const next = params.get("next");
      nav(next && next.startsWith("/") && !next.startsWith("//") ? next : "/", { replace: true });
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Sign-in failed");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="login">
      <form className="login-sheet" onSubmit={submit}>
        <div className="brand">
          <Mark size={28} />
          <span>Remora</span>
        </div>
        <h1>Sign in</h1>
        <p className="muted">
          Paste an API token. On first start the server printed an admin token and saved it to{" "}
          <code>data/initial-admin-token</code>.
        </p>
        <div className="field">
          <label htmlFor="token">API token</label>
          <input
            id="token"
            className="input mono"
            autoFocus
            autoComplete="off"
            spellCheck={false}
            placeholder="rmr_…"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            aria-invalid={!!error}
            aria-describedby={error ? "token-error" : undefined}
          />
          {error && (
            <span className="error" id="token-error" role="alert">
              {error}
            </span>
          )}
        </div>
        <button className="btn btn-primary" type="submit" disabled={busy || token.trim().length < 8}>
          {busy ? "Signing in…" : "Sign in"}
        </button>
        <p className="faint login-foot">
          Lost access? On the server run <code>remora token create --name me --scope admin</code>.
        </p>
      </form>
    </div>
  );
}
