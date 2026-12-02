import Link from "next/link";

export const metadata = {
  title: "Migration",
  description: "Migration guides for Simple License Server API versions.",
  alternates: {
    canonical: "/docs/migration/"
  }
};

export default function MigrationPage() {
  return (
    <section className="docs-content">
      <p className="eyebrow">Migration</p>
      <h1>Upgrade guides</h1>
      <p>Use these guides when moving between published API versions.</p>

      <div className="docs-list" style={{ marginTop: "1rem" }}>
        <Link className="docs-item" href="/docs/migration/0-5-0-to-0-6-0/">
          <div className="eyebrow">Migration</div>
          <h3>0.5.0 -&gt; 0.6.0</h3>
          <p>License import and export, including CSV and LemonSqueezy migration. No breaking changes.</p>
        </Link>

        <Link className="docs-item" href="/docs/migration/0-4-0-to-0-5-0/">
          <div className="eyebrow">Migration · Breaking</div>
          <h3>0.4.0 -&gt; 0.5.0</h3>
          <p>License routes move under /api/v1, one response shape for runtime checks, and license editing endpoints.</p>
        </Link>

        <Link className="docs-item" href="/docs/migration/0-3-0-to-0-4-0/">
          <div className="eyebrow">Migration</div>
          <h3>0.3.0 -&gt; 0.4.0</h3>
          <p>Slug attributes snapshots, metadata clarifications, and the new license-details activation action in the UI.</p>
        </Link>

        <Link className="docs-item" href="/docs/migration/0-2-0-to-0-3-0/">
          <div className="eyebrow">Migration</div>
          <h3>0.2.0 -&gt; 0.3.0</h3>
          <p>Bundled management UI, license registry endpoint, and webhook delivery run log.</p>
        </Link>

        <Link className="docs-item" href="/docs/migration/0-1-0-to-0-2-0/">
          <div className="eyebrow">Migration</div>
          <h3>0.1.0 -&gt; 0.2.0</h3>
          <p>Management API introduction, key model split, and docs/navigation updates.</p>
        </Link>
      </div>
    </section>
  );
}
