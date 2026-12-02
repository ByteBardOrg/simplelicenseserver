import Link from "next/link";
import CodeExample from "../../../../../components/CodeExample";

export const metadata = {
  title: "Importing Licenses",
  description:
    "Move licenses into Simple License Server from LemonSqueezy, another license provider, or another server, without changing your customers' license keys.",
  alternates: {
    canonical: "/docs/guides/importing-licenses/"
  }
};

const jsonExample = `{
  "licenses": [
    {
      "license_key": "38B1460A-5104-4067-A91D-77B872934D51",
      "slug": "pro-yearly",
      "max_activations": 3,
      "created_at": "2024-05-03T12:44:12Z",
      "metadata": { "email": "jane@example.com", "order_id": "1234567" },
      "activations": [
        { "fingerprint": "a1b2c3d4e5f6" },
        { "fingerprint": "0f9e8d7c6b5a" }
      ]
    },
    {
      "license_key": "9C2E1F0B-AAAA-4BBB-8CCC-DDDDEEEEFFFF",
      "slug": "pro-yearly",
      "status": "revoked"
    }
  ]
}`;

const csvExample = `email,key,order_id,instances_count,activation_limit,created_at,fingerprints
jane@example.com,38B1460A-5104-4067-A91D-77B872934D51,1234567,2,3,2024-05-03T12:44:12.000000Z,"a1b2c3d4e5f6; 0f9e8d7c6b5a"
bob@example.com,9C2E1F0B-AAAA-4BBB-8CCC-DDDDEEEEFFFF,1234568,0,1,2024-06-01 08:00:00,`;

const curlExample = `# 1. Check the file. Nothing is written.
curl -sS -X POST "https://licenses.example.com/management/licenses/import?dry_run=true" \\
  -H "Authorization: Bearer <management_key>" \\
  -H "Content-Type: application/json" \\
  --data-binary @licenses.json

# 2. Import it. Safe to repeat: keys that already exist are skipped.
curl -sS -X POST "https://licenses.example.com/management/licenses/import" \\
  -H "Authorization: Bearer <management_key>" \\
  -H "Content-Type: application/json" \\
  --data-binary @licenses.json`;

const reportExample = `{
  "dry_run": false,
  "total": 2,
  "imported": 1,
  "skipped": 1,
  "skipped_licenses": [
    { "index": 1, "license_key": "9C2E1F0B-AAAA-4BBB-8CCC-DDDDEEEEFFFF", "message": "license key already exists" }
  ],
  "error_count": 0,
  "errors": []
}`;

const exportExample = `curl -sS https://old-server.example.com/management/licenses/export \\
  -H "Authorization: Bearer <management_key>" \\
  -o licenses.json`;

const appFallbackExample = `// First launch after the switch: this server may not know the device yet.
let result = await post("/api/v1/validate", { license_key, fingerprint })
if (!result.valid && result.reason === "fingerprint_not_active") {
  // Activating an already-activated device reuses its seat, so this is always safe to call.
  result = await post("/api/v1/activate", { license_key, fingerprint })
}`;

export default function ImportingLicensesGuidePage() {
  return (
    <section className="docs-content">
      <p className="eyebrow">Guide</p>
      <h1>Importing licenses</h1>
      <p>
        Import licenses you have already sold, from LemonSqueezy, another license provider, or another Simple License
        Server, without changing your customers&apos; license keys. Keys are stored exactly as they are. Devices you list
        stay activated, so customers don&apos;t notice the move.
      </p>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>Before you start</h3>
        <ul>
          <li>
            <strong>Create your slugs.</strong> Every imported license belongs to a slug, which sets its product and
            attributes. Imports never create slugs. See <Link href="/docs/concepts/slugs/">Slugs</Link>.
          </li>
          <li>
            <strong>Decide what your app sends as its fingerprint.</strong> A device only stays activated if the
            fingerprint in the import file is exactly what your app will send to <code>/api/v1/validate</code>. If your
            app already gives each device a stable ID, for example the value it sent to LemonSqueezy as{" "}
            <code>instance_name</code>, keep sending that same value as the fingerprint.
          </li>
          <li>
            <strong>Expect no webhooks.</strong> Imports don&apos;t send <code>license.generated</code> or any other
            event, so a webhook that emails customers their key won&apos;t fire for licenses they already bought.
          </li>
        </ul>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>Import from the management UI</h3>
        <ol>
          <li>
            Open <strong>Licenses</strong> and click <strong>Import</strong>.
          </li>
          <li>
            Choose a file: a JSON file in the format below, or a CSV such as a LemonSqueezy license key export. For a
            CSV without a <code>slug</code> column, pick the slug the licenses belong to.
          </li>
          <li>
            The file is checked straight away and nothing is written yet. You either see how many licenses will be
            imported and how many already exist, or a list of problems (up to 100) with their position in the file.
          </li>
          <li>
            Fix any problems and choose the file again, then click <strong>Import</strong>.
          </li>
        </ol>
        <p>
          An import is all or nothing: if any license has a problem, none are imported. Keys that already exist are
          skipped and left unchanged, so you can run the same file again safely, for example after adding a few
          late sales.
        </p>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>JSON format</h3>
        <p>
          This is the same format <Link href="/docs/api/management-licenses-export/">export</Link> produces. The
          management UI imports an export of any size: a file over the per-request limits of 10,000 licenses or 32
          MB is sent in parts automatically. With the API, a larger export has to be split into several valid import
          documents first; creating the slugs on the destination server does not change these limits.
        </p>
        <CodeExample language="json" code={jsonExample} />
        <ul>
          <li>
            <code>license_key</code> and <code>slug</code> are required. Everything else is optional.
          </li>
          <li>
            <code>max_activations</code> defaults to the slug&apos;s seat count, and <code>attributes</code> to a copy
            of the slug&apos;s attributes.
          </li>
          <li>
            <code>expires_at</code> is an RFC3339 timestamp. If it&apos;s missing or <code>null</code>, the license never
            expires. The slug&apos;s expiry policy is not applied to imports.
          </li>
          <li>
            <code>status</code> accepts <code>inactive</code>, <code>active</code>, <code>expired</code> and{" "}
            <code>revoked</code>. <code>revoked</code> imports a revoked license. The other accepted values take their
            status from the devices: <code>active</code> with devices, <code>inactive</code> without.{" "}
            <code>expired</code> also needs an <code>expires_at</code> in the past, so an expired license can&apos;t
            arrive usable. Any other value rejects that license with an error.
          </li>
          <li>
            <code>activations</code> lists devices that stay activated, each with a <code>fingerprint</code> and
            optionally <code>metadata</code>, <code>activated_at</code> and <code>last_validated_at</code>. Devices
            count against <code>max_activations</code>.
          </li>
          <li>
            <code>created_at</code>, <code>activated_at</code> and <code>revoked_at</code> keep the license&apos;s
            history. <code>metadata</code> is for your own fields, such as email or order ID, and is searchable in the
            UI.
          </li>
        </ul>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>CSV format</h3>
        <p>
          The management UI turns a CSV into the JSON format before checking it. Column names are matched without regard
          to case, and spaces count as underscores.
        </p>
        <ul>
          <li>
            <code>key</code> or <code>license_key</code>: the license key (required).
          </li>
          <li>
            <code>activation_limit</code> or <code>max_activations</code>: the seat limit. A blank cell uses the
            slug&apos;s.
          </li>
          <li>
            <code>created_at</code>, <code>expires_at</code>: timestamps. <code>2024-06-01 08:00:00</code> without a
            time zone is read as UTC.
          </li>
          <li>
            <code>status</code>: LemonSqueezy&apos;s <code>disabled</code> becomes revoked.
          </li>
          <li>
            <code>fingerprints</code>: devices that stay activated. Separate several with <code>;</code>.
          </li>
          <li>
            <code>slug</code>: a slug per row. Without this column, every row uses the slug you pick in the UI.
          </li>
          <li>Any other column, such as <code>email</code> or <code>order_id</code>, is saved in the license metadata.</li>
        </ul>
        <CodeExample language="text" code={csvExample} />
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>Migrating from LemonSqueezy</h3>
        <ol>
          <li>
            Export your license keys from the LemonSqueezy dashboard as a CSV. It includes columns such as{" "}
            <code>key</code>, <code>activation_limit</code>, <code>created_at</code>, <code>email</code>,{" "}
            <code>order_id</code> and <code>instances_count</code>.
          </li>
          <li>
            Create a slug for each product. If you sell several products, add a <code>slug</code> column, or import
            one CSV per product.
          </li>
          <li>
            Check <code>activation_limit</code>. Every license here needs at least one seat, so a value of{" "}
            <code>0</code> is rejected. Leave the cell blank to use the slug&apos;s seat count instead.
          </li>
          <li>
            If the export has no <code>status</code> or <code>expires_at</code> column, every license imports as
            usable and never expiring. Add those columns for keys that are disabled or should expire.
          </li>
          <li>
            Decide what to do about devices. The license key export has <code>instances_count</code> but not the
            instances themselves. Either add a <code>fingerprints</code> column with each device&apos;s ID, the same
            value your app sent as <code>instance_name</code>, or leave it out and let each app activate again on its
            first run (see below).
          </li>
          <li>Import the CSV from the management UI and review the check before you confirm.</li>
          <li>Release the app version that talks to this server.</li>
        </ol>
        <p>
          <code>instances_count</code> is only kept as metadata for reference. Seats in use are counted from the
          devices you import.
        </p>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>Devices you didn&apos;t import</h3>
        <p>
          A license imported without a device has all its seats free. The first time that device calls{" "}
          <code>/api/v1/validate</code>, the answer is <code>fingerprint_not_active</code>, because this server has
          never seen it. Have your app activate in that case. Calling activate for a device that is already activated
          just reuses its seat, so it is always safe:
        </p>
        <CodeExample language="typescript" code={appFallbackExample} />
        <p>
          A side effect: devices a customer no longer uses don&apos;t come across, so their seats are free again.
        </p>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>Import with the API</h3>
        <p>
          Send the JSON file to <Link href="/docs/api/management-licenses-import/">POST /management/licenses/import</Link>{" "}
          with your management key. Add <code>?dry_run=true</code> to check the file without writing anything.
        </p>
        <CodeExample language="bash" code={curlExample} />
        <p>
          The response reports what happened. If any license is invalid, the status is <code>422</code>, nothing is
          imported, and <code>errors</code> lists up to 100 problems with their <code>index</code> in{" "}
          <code>licenses</code>. <code>error_count</code> gives the total.
        </p>
        <CodeExample language="json" code={reportExample} />
        <p>
          Each request takes at most 10,000 licenses and 32 MB. Split larger files into several valid import
          documents (the management UI does this for you). Because existing keys are
          skipped, sending the parts one after another is safe.
        </p>
      </div>

      <div className="card" style={{ marginTop: "1rem" }}>
        <h3>Exporting</h3>
        <p>
          Click <strong>Export</strong> on the Licenses page, or call{" "}
          <Link href="/docs/api/management-licenses-export/">GET /management/licenses/export</Link>, to download every
          license and its active devices. Use it as a backup, to move to a new server, or to take your data elsewhere.
        </p>
        <CodeExample language="bash" code={exportExample} />
        <p>
          The file contains every license key, so keep it as safe as a database backup. Slugs aren&apos;t included:
          create them on the receiving server before you import.
        </p>
      </div>

      <p style={{ marginTop: "1rem" }}>
        <Link className="button button-secondary" href="/docs/">
          Back to docs overview
        </Link>
      </p>
    </section>
  );
}
