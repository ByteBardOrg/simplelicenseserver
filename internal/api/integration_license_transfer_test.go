package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"simple-license-server/internal/storage"
)

func TestIntegrationLicenseImportExport(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run integration tests")
	}

	databaseURL := strings.TrimSpace(os.Getenv("INTEGRATION_DATABASE_URL"))
	if databaseURL == "" {
		databaseURL = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	}
	if databaseURL == "" {
		t.Skip("set INTEGRATION_DATABASE_URL (or DATABASE_URL) to run integration tests")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := storage.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("init store: %v", err)
	}
	t.Cleanup(store.Close)

	managementKey := "management_key_integration_123456"
	handler := NewServerWithOptions(
		store,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		map[string]struct{}{managementKey: {}},
		Options{RequestTimeout: 15 * time.Second, RateLimitEnabled: false},
	).Routes()
	auth := map[string]string{"Authorization": "Bearer " + managementKey}

	suffix := strings.ReplaceAll(time.Now().UTC().Format("20060102T150405.000000000"), ".", "")
	slugName := "import-" + strings.ToLower(suffix)
	createSlugRes := doJSONRequest(t, handler, http.MethodPost, "/management/slugs", map[string]any{
		"name":            slugName,
		"max_activations": 2,
		"expiration_type": "forever",
		"attributes":      map[string]any{"tier": "pro"},
	}, auth)
	if createSlugRes.Code != http.StatusCreated {
		t.Fatalf("create slug: %d %s", createSlugRes.Code, createSlugRes.Body.String())
	}

	// Keys in another provider's format, e.g. LemonSqueezy's UUID-style keys.
	activeKey := "LS-" + suffix + "-38B1460A-5104-4067-A91D"
	revokedKey := "LS-" + suffix + "-REVOKED"
	expiredKey := "LS-" + suffix + "-EXPIRED"
	importDoc := map[string]any{
		"licenses": []map[string]any{
			{
				"license_key":     activeKey,
				"slug":            slugName,
				"status":          "active",
				"max_activations": 1,
				"created_at":      "2025-06-01T12:00:00Z",
				"metadata":        map[string]any{"email": "user@example.com", "lemonsqueezy_order_id": 1234},
				"activations": []map[string]any{
					{"fingerprint": "ls-instance-" + suffix, "activated_at": "2025-06-02T08:00:00Z"},
				},
			},
			{"license_key": revokedKey, "slug": slugName, "status": "revoked"},
			{"license_key": expiredKey, "slug": slugName, "expires_at": "2025-01-01T00:00:00Z"},
		},
	}

	dryRes := doJSONRequest(t, handler, http.MethodPost, "/management/licenses/import?dry_run=true", importDoc, auth)
	if dryRes.Code != http.StatusOK {
		t.Fatalf("dry run: %d %s", dryRes.Code, dryRes.Body.String())
	}
	if dry := decodeJSONResponse[importLicensesResponse](t, dryRes); !dry.DryRun || dry.Imported != 3 || dry.Skipped != 0 {
		t.Fatalf("unexpected dry run result %+v", dry)
	}
	if res := doJSONRequest(t, handler, http.MethodPost, "/api/v1/validate", validateRequest{LicenseKey: activeKey, Fingerprint: "x"}, nil); !strings.Contains(res.Body.String(), `"reason":"not_found"`) {
		t.Fatalf("dry run must not create licenses, validate said %s", res.Body.String())
	}

	importRes := doJSONRequest(t, handler, http.MethodPost, "/management/licenses/import", importDoc, auth)
	if importRes.Code != http.StatusOK {
		t.Fatalf("import: %d %s", importRes.Code, importRes.Body.String())
	}
	if result := decodeJSONResponse[importLicensesResponse](t, importRes); result.Imported != 3 {
		t.Fatalf("expected 3 imported, got %+v", result)
	}

	// The imported device keeps working without re-activating.
	validated := decodeJSONResponse[publicLicenseResponse](t, doJSONRequest(t, handler, http.MethodPost, "/api/v1/validate", validateRequest{
		LicenseKey: activeKey, Fingerprint: "ls-instance-" + suffix,
	}, nil))
	if !validated.Valid || validated.License == nil || validated.License.Status != "active" || validated.License.Seats.Used != 1 || validated.License.Seats.Max != 1 {
		t.Fatalf("expected imported seat to validate, got %+v", validated)
	}
	if validated.License.Attributes["tier"] != "pro" {
		t.Fatalf("expected slug attributes snapshotted onto the import, got %+v", validated.License.Attributes)
	}

	// max_activations came from the file (1), not the slug (2), so a second device is refused.
	second := decodeJSONResponse[publicLicenseResponse](t, doJSONRequest(t, handler, http.MethodPost, "/api/v1/activate", activateRequest{
		LicenseKey: activeKey, Fingerprint: "another-device",
	}, nil))
	if second.Valid || second.Reason == nil || *second.Reason != "activation_limit_reached" {
		t.Fatalf("expected activation limit, got %+v", second)
	}

	revoked := decodeJSONResponse[publicLicenseResponse](t, doJSONRequest(t, handler, http.MethodPost, "/api/v1/activate", activateRequest{
		LicenseKey: revokedKey, Fingerprint: "device",
	}, nil))
	if revoked.Valid || revoked.Reason == nil || *revoked.Reason != "revoked" {
		t.Fatalf("expected revoked import to stay revoked, got %+v", revoked)
	}

	expired := decodeJSONResponse[publicLicenseResponse](t, doJSONRequest(t, handler, http.MethodPost, "/api/v1/activate", activateRequest{
		LicenseKey: expiredKey, Fingerprint: "device",
	}, nil))
	if expired.Valid || expired.Reason == nil || *expired.Reason != "expired" {
		t.Fatalf("expected expired import to stay expired, got %+v", expired)
	}

	// Re-running the same import is harmless: every key is skipped.
	rerun := decodeJSONResponse[importLicensesResponse](t, doJSONRequest(t, handler, http.MethodPost, "/management/licenses/import", importDoc, auth))
	if rerun.Imported != 0 || rerun.Skipped != 3 {
		t.Fatalf("expected re-run to skip all 3, got %+v", rerun)
	}

	// One bad license stops the whole import.
	missingSlugKey := "LS-" + suffix + "-MISSING-SLUG"
	newKey := "LS-" + suffix + "-NEW"
	badRes := doJSONRequest(t, handler, http.MethodPost, "/management/licenses/import", map[string]any{
		"licenses": []map[string]any{
			{"license_key": newKey, "slug": slugName},
			{"license_key": missingSlugKey, "slug": "no-such-slug-" + strings.ToLower(suffix)},
		},
	}, auth)
	if badRes.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unknown slug, got %d %s", badRes.Code, badRes.Body.String())
	}
	if res := doJSONRequest(t, handler, http.MethodPost, "/api/v1/validate", validateRequest{LicenseKey: newKey, Fingerprint: "x"}, nil); !strings.Contains(res.Body.String(), `"reason":"not_found"`) {
		t.Fatalf("a failed import must write nothing, validate said %s", res.Body.String())
	}

	exportRes := doJSONRequest(t, handler, http.MethodGet, "/management/licenses/export", nil, auth)
	if exportRes.Code != http.StatusOK {
		t.Fatalf("export: %d %s", exportRes.Code, exportRes.Body.String())
	}
	var doc licenseTransferDocument
	if err := json.Unmarshal(exportRes.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	byKey := map[string]licenseTransferRecord{}
	for _, record := range doc.Licenses {
		byKey[record.LicenseKey] = record
	}

	active, ok := byKey[activeKey]
	if !ok {
		t.Fatalf("export is missing the imported license")
	}
	if active.Status != "active" || active.CreatedAt == nil || *active.CreatedAt != "2025-06-01T12:00:00Z" ||
		active.ActivatedAt == nil || *active.ActivatedAt != "2025-06-02T08:00:00Z" {
		t.Fatalf("exported license lost its history: %+v", active)
	}
	if len(active.Activations) != 1 || active.Activations[0].Fingerprint != "ls-instance-"+suffix || active.Activations[0].LastValidatedAt == nil {
		t.Fatalf("exported activations wrong: %+v", active.Activations)
	}
	if active.Metadata["email"] != "user@example.com" {
		t.Fatalf("exported metadata wrong: %+v", active.Metadata)
	}
	if r := byKey[revokedKey]; r.Status != "revoked" || r.RevokedAt == nil {
		t.Fatalf("exported revoked license wrong: %+v", r)
	}

	// Large integers survive Postgres and the export exactly, and a seat without an activated_at gets the
	// same time as the license's activated_at.
	bigKey := "LS-" + suffix + "-BIGINT"
	bigRes := doJSONRequest(t, handler, http.MethodPost, "/management/licenses/import", json.RawMessage(`{"licenses": [{
		"license_key": "`+bigKey+`", "slug": "`+slugName+`",
		"metadata": {"order_id": 9007199254740993},
		"activations": [{"fingerprint": "big-fp"}]
	}]}`), auth)
	if bigRes.Code != http.StatusOK {
		t.Fatalf("big int import: %d %s", bigRes.Code, bigRes.Body.String())
	}
	bigExport := doJSONRequest(t, handler, http.MethodGet, "/management/licenses/export", nil, auth)
	if !strings.Contains(bigExport.Body.String(), `"order_id":9007199254740993`) {
		t.Fatalf("expected the exact order_id in the export")
	}
	var bigDoc licenseTransferDocument
	if err := json.Unmarshal(bigExport.Body.Bytes(), &bigDoc); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	for _, record := range bigDoc.Licenses {
		if record.LicenseKey != bigKey {
			continue
		}
		if record.ActivatedAt == nil || len(record.Activations) != 1 || record.Activations[0].ActivatedAt == nil ||
			*record.ActivatedAt != *record.Activations[0].ActivatedAt {
			t.Fatalf("license activated_at and its seat's time differ: %+v", record)
		}
	}

	// The export is a valid import: into this server, every key already exists. Only this test's
	// licenses are sent, since a shared database may hold more than one import's worth.
	ours := doc
	ours.Licenses = nil
	for _, record := range doc.Licenses {
		if strings.Contains(record.LicenseKey, suffix) && record.LicenseKey != bigKey {
			ours.Licenses = append(ours.Licenses, record)
		}
	}
	reimport := decodeJSONResponse[importLicensesResponse](t, doJSONRequest(t, handler, http.MethodPost, "/management/licenses/import?dry_run=true", ours, auth))
	if reimport.ErrorCount != 0 || reimport.Imported != 0 || reimport.Skipped != 3 {
		t.Fatalf("expected export to re-import as all skipped, got %+v", reimport)
	}
}
