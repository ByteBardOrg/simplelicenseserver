package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"simple-license-server/internal/storage"
)

const testManagementKey = "management_key_dev_123456"

func doImport(t *testing.T, handler http.Handler, query, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/management/licenses/import"+query, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testManagementKey)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func TestImportLicensesRequiresManagementKey(t *testing.T) {
	handler := newTestServer(stubService{})
	req := httptest.NewRequest(http.MethodPost, "/management/licenses/import", strings.NewReader(`{"licenses":[]}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestImportLicensesPassesParsedLicensesToStorage(t *testing.T) {
	var got storage.ImportLicensesParams
	handler := newTestServer(stubService{
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			got = params
			return storage.ImportLicensesResult{
				Imported: 1,
				Skipped:  []storage.ImportIssue{{Index: 1, LicenseKey: "EXISTING-KEY", Message: "license key already exists"}},
			}, nil
		},
	})

	rr := doImport(t, handler, "?dry_run=true", `{
		"format": "simple-license-server/licenses",
		"version": 1,
		"licenses": [
			{
				"license_key": "  38B1460A-5104-4067-A91D-77B872934D51 ",
				"slug": "pro",
				"status": "revoked",
				"max_activations": 3,
				"expires_at": "2027-01-02T03:04:05Z",
				"revoked_at": "2026-05-01T00:00:00Z",
				"metadata": {"email": "user@example.com"},
				"activations": [
					{"fingerprint": "device-a", "activated_at": "2026-02-01T10:00:00Z"},
					{"fingerprint": "device-b"}
				]
			},
			{"license_key": "EXISTING-KEY", "slug": "pro", "attributes": {}}
		]
	}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	if !got.DryRun {
		t.Fatalf("expected dry run to be passed through")
	}
	if len(got.Licenses) != 2 {
		t.Fatalf("expected 2 licenses, got %d", len(got.Licenses))
	}

	first := got.Licenses[0]
	if first.Key != "38B1460A-5104-4067-A91D-77B872934D51" {
		t.Fatalf("expected trimmed key preserved as given, got %q", first.Key)
	}
	if !first.Revoked || first.RevokedAt == nil || first.RevokedAt.Format(time.RFC3339) != "2026-05-01T00:00:00Z" {
		t.Fatalf("expected revoked license with revoked_at, got %+v", first)
	}
	if first.MaxActivations == nil || *first.MaxActivations != 3 {
		t.Fatalf("expected max_activations 3, got %v", first.MaxActivations)
	}
	if first.ExpiresAt == nil || !first.ExpiresAt.Equal(time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("expected expires_at kept, got %v", first.ExpiresAt)
	}
	if first.Attributes != nil {
		t.Fatalf("expected omitted attributes to stay nil (slug default), got %v", first.Attributes)
	}
	if len(first.Activations) != 2 || first.Activations[0].ActivatedAt == nil || first.Activations[1].ActivatedAt != nil {
		t.Fatalf("unexpected activations %+v", first.Activations)
	}

	second := got.Licenses[1]
	if second.Revoked || second.MaxActivations != nil || second.ExpiresAt != nil {
		t.Fatalf("expected defaults for the second license, got %+v", second)
	}
	if second.Attributes == nil || len(second.Attributes) != 0 {
		t.Fatalf("expected explicit empty attributes, got %v", second.Attributes)
	}
	if second.Metadata == nil {
		t.Fatalf("expected metadata defaulted to an empty object")
	}

	var resp importLicensesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.DryRun || resp.Total != 2 || resp.Imported != 1 || resp.Skipped != 1 || len(resp.SkippedLicenses) != 1 || resp.ErrorCount != 0 {
		t.Fatalf("unexpected response %+v", resp)
	}
}

func TestImportLicensesReportsEveryInvalidLicenseWithoutWriting(t *testing.T) {
	var storageParams *storage.ImportLicensesParams
	handler := newTestServer(stubService{
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			storageParams = &params
			return storage.ImportLicensesResult{Imported: len(params.Licenses)}, nil
		},
	})

	rr := doImport(t, handler, "", `{"licenses": [
		{"license_key": "OK-KEY-1", "slug": "pro"},
		{"license_key": "", "slug": "pro"},
		{"license_key": "HAS SPACE", "slug": "pro"},
		{"license_key": "OK-KEY-1", "slug": "pro"},
		{"license_key": "BAD-SLUG", "slug": "Not A Slug"},
		{"license_key": "BAD-TIME", "slug": "pro", "expires_at": "next tuesday"},
		{"license_key": "BAD-STATUS", "slug": "pro", "status": "disabled"},
		{"license_key": "BAD-MAX", "slug": "pro", "max_activations": 0},
		{"license_key": "DUP-FP", "slug": "pro", "activations": [{"fingerprint": "a"}, {"fingerprint": "a"}]},
		{"license_key": "REVOKED-AT", "slug": "pro", "revoked_at": "2026-01-01T00:00:00Z"}
	]}`)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d body=%s", rr.Code, rr.Body.String())
	}
	if storageParams == nil || !storageParams.DryRun || len(storageParams.Licenses) != 1 {
		t.Fatalf("expected only a dry run of the one valid license, got %+v", storageParams)
	}

	var resp importLicensesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCount != 9 || len(resp.Errors) != 9 || resp.Imported != 0 {
		t.Fatalf("expected 9 errors and nothing imported, got %+v", resp)
	}
	wantIndexes := []int{1, 2, 3, 4, 5, 6, 7, 8, 9}
	for i, issue := range resp.Errors {
		if issue.Index != wantIndexes[i] {
			t.Fatalf("expected error %d at index %d, got %+v", i, wantIndexes[i], issue)
		}
	}
	if !strings.Contains(resp.Errors[2].Message, "duplicates licenses[0]") {
		t.Fatalf("expected duplicate key error, got %q", resp.Errors[2].Message)
	}
}

func TestImportLicensesMergesStorageErrorsWithFileErrors(t *testing.T) {
	handler := newTestServer(stubService{
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			// params holds the file's licenses 0 and 2; report the second (file index 2) as an unknown slug.
			return storage.ImportLicensesResult{
				Skipped: []storage.ImportIssue{{Index: 0, LicenseKey: params.Licenses[0].Key, Message: "license key already exists"}},
				Errors:  []storage.ImportIssue{{Index: 1, LicenseKey: params.Licenses[1].Key, Message: "slug not found"}},
			}, nil
		},
	})

	rr := doImport(t, handler, "", `{"licenses": [
		{"license_key": "EXISTS", "slug": "pro"},
		{"license_key": "", "slug": "pro"},
		{"license_key": "UNKNOWN-SLUG", "slug": "nope"}
	]}`)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d body=%s", rr.Code, rr.Body.String())
	}

	var resp importLicensesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ErrorCount != 2 || resp.Errors[0].Index != 1 || resp.Errors[1].Index != 2 || resp.Errors[1].LicenseKey != "UNKNOWN-SLUG" {
		t.Fatalf("expected file errors at indexes 1 and 2, got %+v", resp.Errors)
	}
	if resp.Skipped != 1 || resp.SkippedLicenses[0].Index != 0 {
		t.Fatalf("expected skipped license at index 0, got %+v", resp.SkippedLicenses)
	}
}

func TestImportLicensesStorageErrorsAre422(t *testing.T) {
	handler := newTestServer(stubService{
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			return storage.ImportLicensesResult{
				Imported: 0,
				Errors:   []storage.ImportIssue{{Index: 0, LicenseKey: "K1", Message: `slug "missing" not found; create it before importing`}},
			}, nil
		},
	})

	rr := doImport(t, handler, "", `{"licenses": [{"license_key": "K1", "slug": "missing"}]}`)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "create it before importing") {
		t.Fatalf("expected slug error in body, got %s", rr.Body.String())
	}
}

func TestImportLicensesRejectsBadDocuments(t *testing.T) {
	handler := newTestServer(stubService{})
	cases := map[string]struct {
		query string
		body  string
	}{
		"wrong format":    {body: `{"format": "lemonsqueezy", "licenses": [{"license_key": "K", "slug": "pro"}]}`},
		"newer version":   {body: `{"version": 2, "licenses": [{"license_key": "K", "slug": "pro"}]}`},
		"no licenses":     {body: `{"licenses": []}`},
		"unknown field":   {body: `{"licenses": [{"license_key": "K", "slug": "pro", "expire_at": "x"}]}`},
		"bad dry_run":     {query: "?dry_run=maybe", body: `{"licenses": [{"license_key": "K", "slug": "pro"}]}`},
		"not json object": {body: `[]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rr := doImport(t, handler, tc.query, tc.body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestImportLicensesAcceptsBodiesLargerThanDefaultLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"licenses": [`)
	for i := 0; i < 4000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"license_key": "KEY-%06d", "slug": "pro", "metadata": {"note": "`, i)
		b.WriteString(strings.Repeat("x", 200))
		b.WriteString(`"}}`)
	}
	b.WriteString(`]}`)
	if b.Len() <= maxBodyBytes {
		t.Fatalf("test body should exceed the default limit, got %d bytes", b.Len())
	}

	rr := doImport(t, newTestServer(stubService{}), "", b.String())
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%.300s", rr.Code, rr.Body.String())
	}
}

func TestExportLicensesRoundTripsThroughImport(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	revoked := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	exported := []storage.ExportedLicense{
		{
			Key:            "ABCDEF-ABCDEF-ABCDEF-ABCDEF-ABCDEF",
			Slug:           "pro",
			Status:         "active",
			MaxActivations: 2,
			CreatedAt:      created,
			ActivatedAt:    &created,
			Metadata:       map[string]any{"email": "user@example.com"},
			Attributes:     map[string]any{"tier": "pro"},
			Activations: []storage.ExportedActivation{
				{Fingerprint: "device-a", Metadata: map[string]any{}, ActivatedAt: created, LastValidatedAt: &created},
			},
		},
		{
			Key:            "REVOKED-KEY",
			Slug:           "default",
			Status:         "revoked",
			MaxActivations: 1,
			CreatedAt:      created,
			RevokedAt:      &revoked,
			Metadata:       map[string]any{},
			Attributes:     map[string]any{},
			Activations:    []storage.ExportedActivation{},
		},
	}

	var imported storage.ImportLicensesParams
	handler := newTestServer(stubService{
		exportLicensesFn: func(ctx context.Context) ([]storage.ExportedLicense, error) { return exported, nil },
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			imported = params
			return storage.ImportLicensesResult{Imported: len(params.Licenses)}, nil
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/management/licenses/export", nil)
	req.Header.Set("Authorization", "Bearer "+testManagementKey)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if cd := rr.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="licenses-`) {
		t.Fatalf("expected attachment content disposition, got %q", cd)
	}

	var doc licenseTransferDocument
	if err := json.Unmarshal(rr.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if doc.Format != licenseTransferFormat || doc.Version != licenseTransferVersion || doc.ExportedAt == nil || len(doc.Licenses) != 2 {
		t.Fatalf("unexpected export document header %+v", doc)
	}

	importRes := doImport(t, handler, "", rr.Body.String())
	if importRes.Code != http.StatusOK {
		t.Fatalf("expected the export to import cleanly, got %d body=%s", importRes.Code, importRes.Body.String())
	}

	first := imported.Licenses[0]
	if first.Key != exported[0].Key || first.Slug != "pro" || first.Revoked || first.CreatedAt == nil || !first.CreatedAt.Equal(created) {
		t.Fatalf("first license did not round trip: %+v", first)
	}
	if first.MaxActivations == nil || *first.MaxActivations != 2 || first.Attributes["tier"] != "pro" {
		t.Fatalf("first license limits/attributes did not round trip: %+v", first)
	}
	if len(first.Activations) != 1 || first.Activations[0].Fingerprint != "device-a" || first.Activations[0].LastValidatedAt == nil {
		t.Fatalf("activations did not round trip: %+v", first.Activations)
	}

	second := imported.Licenses[1]
	if !second.Revoked || second.RevokedAt == nil || !second.RevokedAt.Equal(revoked) || second.ExpiresAt != nil {
		t.Fatalf("revoked license did not round trip: %+v", second)
	}
}

func TestExportRouteIsNotTreatedAsLicenseID(t *testing.T) {
	handler := newTestServer(stubService{
		getLicenseFn: func(ctx context.Context, licenseID string) (storage.LicenseDetail, error) {
			t.Fatalf("GET /management/licenses/export must not reach the get-license handler")
			return storage.LicenseDetail{}, nil
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/management/licenses/export", nil)
	req.Header.Set("Authorization", "Bearer "+testManagementKey)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"licenses":[]`) {
		t.Fatalf("expected empty export, got %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestImportLicensesKeepsLargeIntegersExact(t *testing.T) {
	var got storage.ImportLicensesParams
	handler := newTestServer(stubService{
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			got = params
			return storage.ImportLicensesResult{Imported: len(params.Licenses)}, nil
		},
	})

	// 2^53 + 1 cannot be represented as a float64.
	rr := doImport(t, handler, "", `{"licenses": [{
		"license_key": "BIG-INT", "slug": "pro",
		"metadata": {"order_id": 9007199254740993, "nested": {"ids": [9007199254740995]}},
		"attributes": {"seats": 9007199254740997},
		"activations": [{"fingerprint": "fp", "metadata": {"n": 9007199254740999}}]
	}]}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	license := got.Licenses[0]
	encoded, err := json.Marshal([]any{license.Metadata, license.Attributes, license.Activations[0].Metadata})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `[{"nested":{"ids":[9007199254740995]},"order_id":9007199254740993},{"seats":9007199254740997},{"n":9007199254740999}]`
	if string(encoded) != want {
		t.Fatalf("numbers were not kept exactly:\n got %s\nwant %s", encoded, want)
	}
}

func TestExportLicensesKeepsLargeIntegersExact(t *testing.T) {
	handler := newTestServer(stubService{
		exportLicensesFn: func(ctx context.Context) ([]storage.ExportedLicense, error) {
			return []storage.ExportedLicense{{
				Key: "BIG-INT", Slug: "pro", Status: "inactive", MaxActivations: 1,
				Metadata:    map[string]any{"order_id": json.Number("9007199254740993")},
				Attributes:  map[string]any{},
				Activations: []storage.ExportedActivation{},
			}}, nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/management/licenses/export", nil)
	req.Header.Set("Authorization", "Bearer "+testManagementKey)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !strings.Contains(rr.Body.String(), `"order_id":9007199254740993`) {
		t.Fatalf("expected the exact integer in the export, got %s", rr.Body.String())
	}
}

func TestImportLicensesExpiredStatusNeedsPastExpiry(t *testing.T) {
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	cases := map[string]struct {
		record string
		ok     bool
	}{
		"expired without expires_at": {record: `{"license_key": "K", "slug": "pro", "status": "expired"}`},
		"expired in the future":      {record: `{"license_key": "K", "slug": "pro", "status": "expired", "expires_at": "` + future + `"}`},
		"expired in the past":        {record: `{"license_key": "K", "slug": "pro", "status": "expired", "expires_at": "` + past + `"}`, ok: true},
		"active without expiry":      {record: `{"license_key": "K", "slug": "pro", "status": "active"}`, ok: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rr := doImport(t, newTestServer(stubService{}), "", `{"licenses": [`+tc.record+`]}`)
			if tc.ok && rr.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
			}
			if !tc.ok && (rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "expires_at must be set to a time in the past")) {
				t.Fatalf("expected 422 about expires_at, got %d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestImportLicensesDryRunQueryIsStrict(t *testing.T) {
	body := `{"licenses": [{"license_key": "K", "slug": "pro"}]}`
	for _, query := range []string{"?dry_run=%zz", "?dry_run=true&x=%zz", "?dry_run=true&dry_run=false", "?dry_run="} {
		t.Run(query, func(t *testing.T) {
			called := false
			handler := newTestServer(stubService{
				importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
					called = true
					return storage.ImportLicensesResult{}, nil
				},
			})
			rr := doImport(t, handler, query, body)
			if rr.Code != http.StatusBadRequest || called {
				t.Fatalf("expected 400 without touching storage, got %d (called=%v) body=%s", rr.Code, called, rr.Body.String())
			}
		})
	}

	for query, wantDryRun := range map[string]bool{"": false, "?dry_run=true": true, "?dry_run=1": true, "?dry_run=false": false} {
		var got *storage.ImportLicensesParams
		handler := newTestServer(stubService{
			importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
				got = &params
				return storage.ImportLicensesResult{Imported: 1}, nil
			},
		})
		if rr := doImport(t, handler, query, body); rr.Code != http.StatusOK || got == nil || got.DryRun != wantDryRun {
			t.Fatalf("query %q: expected dry run %v, got code %d params %+v", query, wantDryRun, rr.Code, got)
		}
	}
}

func TestImportLicensesRejectsNULCharacters(t *testing.T) {
	cases := map[string]string{
		"fingerprint":         `{"license_key": "K", "slug": "pro", "activations": [{"fingerprint": "fp\u0000x"}]}`,
		"metadata value":      `{"license_key": "K", "slug": "pro", "metadata": {"note": "a\u0000b"}}`,
		"nested metadata key": `{"license_key": "K", "slug": "pro", "metadata": {"a": {"b\u0000": 1}}}`,
		"attributes array":    `{"license_key": "K", "slug": "pro", "attributes": {"list": ["ok", "x\u0000"]}}`,
		"activation metadata": `{"license_key": "K", "slug": "pro", "activations": [{"fingerprint": "fp", "metadata": {"n": "\u0000"}}]}`,
	}
	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			rr := doImport(t, newTestServer(stubService{}), "?dry_run=true", `{"licenses": [`+record+`]}`)
			if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "NUL") {
				t.Fatalf("expected 422 about NUL, got %d body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestExportLicensesDoesNotHTMLEscape(t *testing.T) {
	handler := newTestServer(stubService{
		exportLicensesFn: func(ctx context.Context) ([]storage.ExportedLicense, error) {
			return []storage.ExportedLicense{{
				Key: "K", Slug: "pro", Status: "inactive", MaxActivations: 1,
				Metadata:    map[string]any{"note": "<a&b>"},
				Attributes:  map[string]any{},
				Activations: []storage.ExportedActivation{},
			}}, nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/management/licenses/export", nil)
	req.Header.Set("Authorization", "Bearer "+testManagementKey)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"note":"<a&b>"`) {
		t.Fatalf("expected <, > and & written as is, got %d %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}
}

func TestImportLicensesAcceptsMoreThanAThousandDevices(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"licenses": [{"license_key": "MANY", "slug": "pro", "max_activations": 1500, "activations": [`)
	for i := 0; i < 1500; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"fingerprint": "fp-%d"}`, i)
	}
	b.WriteString(`]}]}`)

	var got storage.ImportLicensesParams
	handler := newTestServer(stubService{
		importLicensesFn: func(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error) {
			got = params
			return storage.ImportLicensesResult{Imported: 1}, nil
		},
	})
	if rr := doImport(t, handler, "", b.String()); rr.Code != http.StatusOK || len(got.Licenses[0].Activations) != 1500 {
		t.Fatalf("expected a license with 1,500 devices to import, got %d", rr.Code)
	}
}
