import { Link } from "react-router";

export function NotFound() {
  return (
    <div className="page">
      <div className="empty">
        <h3>That page doesn't exist</h3>
        <p>The link may be from a pipeline or machine that was removed.</p>
        <Link to="/" className="btn btn-secondary">
          Go to builds
        </Link>
      </div>
    </div>
  );
}
