import Link from "next/link";

export const metadata = {
  title: "0.5.0 -> 0.6.0 Migration",
  description: "How to upgrade from Simple License Server 0.5.0 to 0.6.0: license import and export, no breaking changes.",
  alternates: {
    canonical: "/docs/migration/0-5-0-to-0-6-0/"
  }
};

export default function Migration050To060Page() {
  return (
    <section className="docs-content">
      <p className="eyebrow">Migration</p>
      <h1>0.5.0 -&gt; 0.6.0</h1>
      <p>
        Version 0.6.0 adds license import and export and has no breaking changes. Existing endpoints, response shapes,
        configuration and the database schema are unchanged, so upgrading is a matter of deploying the new version.
      </p>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>1. Import and export licenses</h3>
        <ul>
          <li>
            <Link href="/docs/api/management-licenses-export/">
              <code>GET /management/licenses/export</code>
            </Link>
            : download every license and its active devices as one JSON file.
          </li>
          <li>
            <Link href="/docs/api/management-licenses-import/">
              <code>POST /management/licenses/import</code>
            </Link>
            : create licenses with keys issued elsewhere, so customers keep the keys they have. Add{" "}
            <code>?dry_run=true</code> to check a file without writing anything.
          </li>
          <li>
            The management UI has <strong>Import</strong> and <strong>Export</strong> buttons on the Licenses page. Import
            also accepts a CSV, such as a LemonSqueezy license key export, and sends files over the per-request
            limits (10,000 licenses or 32 MB) in parts automatically.
          </li>
          <li>
            Imports send no webhooks, so receivers such as key-delivery emails don&apos;t fire for licenses that were
            already sold.
          </li>
        </ul>
        <p>
          See <Link href="/docs/guides/importing-licenses/">Importing Licenses</Link> for the file format and a
          step-by-step LemonSqueezy migration.
        </p>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>2. Safer serving of the bundled UI</h3>
        <p>
          The management UI&apos;s files are now served through a root confined to the UI directory, so a symlink placed
          inside that directory can no longer expose files outside it. URLs and behaviour are unchanged, and no
          configuration is needed.
        </p>
      </div>

      <p style={{ marginTop: "1rem" }}>
        <Link className="button button-secondary" href="/docs/migration/">
          Back to migration guides
        </Link>
      </p>
    </section>
  );
}
