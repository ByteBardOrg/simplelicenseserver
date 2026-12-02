package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"simple-license-server/internal/storage"
)

// The export file and the import request body share one format, so an export can be imported as is.
const (
	licenseTransferFormat  = "simple-license-server/licenses"
	licenseTransferVersion = 1

	// maxImportBodyBytes is the only bound on a single license's size, including its devices: a slug's seat
	// limit has no maximum, so an exported license may list any number of active devices and must still import.
	maxImportBodyBytes      = 32 << 20
	maxImportLicenses       = 10000
	maxReportedImportIssues = 100
)

type licenseTransferDocument struct {
	Format     string                  `json:"format"`
	Version    int                     `json:"version"`
	ExportedAt *string                 `json:"exported_at,omitempty"`
	Licenses   []licenseTransferRecord `json:"licenses"`
}

// Timestamps are strings rather than time.Time so a bad value is reported against its license
// instead of failing the whole document.
type licenseTransferRecord struct {
	LicenseKey     string                      `json:"license_key"`
	Slug           string                      `json:"slug"`
	Status         string                      `json:"status"`
	MaxActivations *int                        `json:"max_activations"`
	ExpiresAt      *string                     `json:"expires_at"`
	CreatedAt      *string                     `json:"created_at"`
	ActivatedAt    *string                     `json:"activated_at"`
	RevokedAt      *string                     `json:"revoked_at"`
	Metadata       map[string]any              `json:"metadata"`
	Attributes     map[string]any              `json:"attributes"`
	Activations    []licenseTransferActivation `json:"activations"`
}

type licenseTransferActivation struct {
	Fingerprint     string         `json:"fingerprint"`
	Metadata        map[string]any `json:"metadata"`
	ActivatedAt     *string        `json:"activated_at"`
	LastValidatedAt *string        `json:"last_validated_at"`
}

type importIssueResponse struct {
	Index      int    `json:"index"`
	LicenseKey string `json:"license_key"`
	Message    string `json:"message"`
}

// Skipped and ErrorCount are full counts; SkippedLicenses and Errors list at most maxReportedImportIssues.
type importLicensesResponse struct {
	DryRun          bool                  `json:"dry_run"`
	Total           int                   `json:"total"`
	Imported        int                   `json:"imported"`
	Skipped         int                   `json:"skipped"`
	SkippedLicenses []importIssueResponse `json:"skipped_licenses"`
	ErrorCount      int                   `json:"error_count"`
	Errors          []importIssueResponse `json:"errors"`
}

func (s *Server) handleExportLicenses(w http.ResponseWriter, r *http.Request) {
	exported, err := s.service.ExportLicenses(r.Context())
	if err != nil {
		s.writeUnexpectedError(w, "failed to export licenses", err)
		return
	}

	now := time.Now().UTC()
	exportedAt := now.Format(time.RFC3339)
	doc := licenseTransferDocument{
		Format:     licenseTransferFormat,
		Version:    licenseTransferVersion,
		ExportedAt: &exportedAt,
		Licenses:   make([]licenseTransferRecord, 0, len(exported)),
	}
	for _, license := range exported {
		doc.Licenses = append(doc.Licenses, mapLicenseTransferRecord(license))
	}

	// Written without HTML escaping: json.Marshal turns <, > and & into six-byte \u003c sequences, which
	// would make an exported license larger than the request it was imported in, possibly too large to import
	// again. The response is a JSON attachment, never HTML, so the escaping protects nothing here.
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(doc); err != nil {
		s.writeUnexpectedError(w, "failed to encode license export", err)
		return
	}

	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="licenses-%s.json"`, now.Format("20060102-150405")))
	writeRawJSON(w, http.StatusOK, body.Bytes())
}

func mapLicenseTransferRecord(license storage.ExportedLicense) licenseTransferRecord {
	maxActivations := license.MaxActivations
	createdAt := license.CreatedAt.Format(time.RFC3339Nano)

	activations := make([]licenseTransferActivation, 0, len(license.Activations))
	for _, activation := range license.Activations {
		activatedAt := activation.ActivatedAt.Format(time.RFC3339Nano)
		activations = append(activations, licenseTransferActivation{
			Fingerprint:     activation.Fingerprint,
			Metadata:        activation.Metadata,
			ActivatedAt:     &activatedAt,
			LastValidatedAt: rfc3339NanoPtr(activation.LastValidatedAt),
		})
	}

	return licenseTransferRecord{
		LicenseKey:     license.Key,
		Slug:           license.Slug,
		Status:         license.Status,
		MaxActivations: &maxActivations,
		ExpiresAt:      rfc3339NanoPtr(license.ExpiresAt),
		CreatedAt:      &createdAt,
		ActivatedAt:    rfc3339NanoPtr(license.ActivatedAt),
		RevokedAt:      rfc3339NanoPtr(license.RevokedAt),
		Metadata:       license.Metadata,
		Attributes:     license.Attributes,
		Activations:    activations,
	}
}

func rfc3339NanoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	v := t.UTC().Format(time.RFC3339Nano)
	return &v
}

// handleImportLicenses creates licenses with the keys given in the body, so licenses issued elsewhere
// (another server, or a provider being migrated away from) keep working. Keys that already exist are
// skipped, which makes an import safe to re-run. If any license is invalid nothing is imported.
// ?dry_run=true runs every check without writing.
//
// Imports deliberately emit no license.generated webhooks: these licenses were already issued, and
// receivers such as a "send the key to the customer" hook must not fire again for each one.
func (s *Server) handleImportLicenses(w http.ResponseWriter, r *http.Request) {
	dryRun, err := parseDryRunQuery(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	var doc licenseTransferDocument
	// Numbers in metadata and attributes stay json.Number, so large integers are not rounded via float64.
	if err := decodeJSONWithLimit(r, &doc, maxImportBodyBytes, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	if doc.Format != "" && doc.Format != licenseTransferFormat {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("format must be %q", licenseTransferFormat)})
		return
	}
	if doc.Version != 0 && doc.Version != licenseTransferVersion {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("unsupported version %d; this server reads version %d", doc.Version, licenseTransferVersion)})
		return
	}
	if len(doc.Licenses) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "licenses must contain at least one license"})
		return
	}
	if len(doc.Licenses) > maxImportLicenses {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("licenses exceeds %d per import; split the file", maxImportLicenses)})
		return
	}

	params := storage.ImportLicensesParams{DryRun: dryRun, Licenses: make([]storage.ImportLicense, 0, len(doc.Licenses))}
	// fileIndex maps a position in params.Licenses back to its position in the file.
	fileIndex := make([]int, 0, len(doc.Licenses))
	issues := make([]storage.ImportIssue, 0)
	seenKeys := make(map[string]int, len(doc.Licenses))
	now := time.Now().UTC()
	for idx, record := range doc.Licenses {
		license, err := parseImportLicense(record, now)
		if err == nil {
			if first, dup := seenKeys[license.Key]; dup {
				err = fmt.Errorf("license_key duplicates licenses[%d]", first)
			} else {
				seenKeys[license.Key] = idx
			}
		}
		if err != nil {
			issues = append(issues, storage.ImportIssue{Index: idx, LicenseKey: strings.TrimSpace(record.LicenseKey), Message: err.Error()})
			continue
		}
		params.Licenses = append(params.Licenses, license)
		fileIndex = append(fileIndex, idx)
	}

	// With invalid licenses in the file nothing will be written, but the valid ones still go through a
	// dry run so that problems only storage can see (such as unknown slugs) are reported in the same pass.
	if len(issues) > 0 {
		params.DryRun = true
	}

	result := storage.ImportLicensesResult{}
	if len(params.Licenses) > 0 {
		var err error
		result, err = s.service.ImportLicenses(r.Context(), params)
		if err != nil {
			s.writeUnexpectedError(w, "failed to import licenses", err)
			return
		}
	}

	for i := range result.Skipped {
		result.Skipped[i].Index = fileIndex[result.Skipped[i].Index]
	}
	for _, issue := range result.Errors {
		issue.Index = fileIndex[issue.Index]
		issues = append(issues, issue)
	}
	sort.SliceStable(issues, func(i, j int) bool { return issues[i].Index < issues[j].Index })

	resp := importLicensesResponse{DryRun: dryRun, Total: len(doc.Licenses)}
	resp.SkippedLicenses, resp.Skipped = mapImportIssues(result.Skipped)
	resp.Errors, resp.ErrorCount = mapImportIssues(issues)
	if resp.ErrorCount > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, resp)
		return
	}

	resp.Imported = result.Imported
	if !dryRun && result.Imported > 0 {
		s.logger.Info("licenses imported", "imported", result.Imported, "skipped", len(result.Skipped))
	}
	writeJSON(w, http.StatusOK, resp)
}

func mapImportIssues(issues []storage.ImportIssue) ([]importIssueResponse, int) {
	out := make([]importIssueResponse, 0, min(len(issues), maxReportedImportIssues))
	for _, issue := range issues {
		if len(out) == maxReportedImportIssues {
			break
		}
		out = append(out, importIssueResponse{Index: issue.Index, LicenseKey: issue.LicenseKey, Message: issue.Message})
	}
	return out, len(issues)
}

func parseImportLicense(record licenseTransferRecord, now time.Time) (storage.ImportLicense, error) {
	key := strings.TrimSpace(record.LicenseKey)
	if err := requireField(key, "license_key"); err != nil {
		return storage.ImportLicense{}, err
	}
	if err := validateFieldLength(key, "license_key", maxLicenseKeyLength); err != nil {
		return storage.ImportLicense{}, err
	}
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return storage.ImportLicense{}, fmt.Errorf("license_key must not contain whitespace or control characters")
	}

	slug := strings.TrimSpace(record.Slug)
	if err := requireField(slug, "slug"); err != nil {
		return storage.ImportLicense{}, err
	}
	if err := validateSlugName(slug); err != nil {
		return storage.ImportLicense{}, err
	}

	license := storage.ImportLicense{Key: key, Slug: slug, MaxActivations: record.MaxActivations}

	status := strings.TrimSpace(record.Status)
	switch status {
	case "", "inactive", "active", "expired":
		// Not revoked. The stored status follows from the imported seats, and expiry from expires_at.
	case "revoked":
		license.Revoked = true
	default:
		return storage.ImportLicense{}, fmt.Errorf("status must be one of inactive, active, expired, or revoked")
	}

	if record.MaxActivations != nil && *record.MaxActivations <= 0 {
		return storage.ImportLicense{}, fmt.Errorf("max_activations must be greater than 0")
	}

	var err error
	if license.ExpiresAt, err = parseImportTime(record.ExpiresAt, "expires_at"); err != nil {
		return storage.ImportLicense{}, err
	}
	if license.CreatedAt, err = parseImportTime(record.CreatedAt, "created_at"); err != nil {
		return storage.ImportLicense{}, err
	}
	if license.ActivatedAt, err = parseImportTime(record.ActivatedAt, "activated_at"); err != nil {
		return storage.ImportLicense{}, err
	}
	if license.RevokedAt, err = parseImportTime(record.RevokedAt, "revoked_at"); err != nil {
		return storage.ImportLicense{}, err
	}
	if license.RevokedAt != nil && !license.Revoked {
		return storage.ImportLicense{}, fmt.Errorf("revoked_at is set but status is not revoked")
	}
	// Expiry is only ever derived from expires_at, so an "expired" license without a past expires_at
	// would arrive usable. Refuse it rather than silently reviving it.
	if status == "expired" && (license.ExpiresAt == nil || license.ExpiresAt.After(now)) {
		return storage.ImportLicense{}, fmt.Errorf("status is expired, so expires_at must be set to a time in the past")
	}

	license.Metadata = record.Metadata
	if license.Metadata == nil {
		license.Metadata = map[string]any{}
	}
	if err := validateMetadata(license.Metadata); err != nil {
		return storage.ImportLicense{}, err
	}
	if err := rejectNULInJSON(license.Metadata, "metadata"); err != nil {
		return storage.ImportLicense{}, err
	}
	// Left out (nil) means the slug's attributes, like a generated license.
	license.Attributes = record.Attributes
	if err := validateAttributes(license.Attributes); err != nil {
		return storage.ImportLicense{}, err
	}
	if err := rejectNULInJSON(license.Attributes, "attributes"); err != nil {
		return storage.ImportLicense{}, err
	}

	seen := make(map[string]struct{}, len(record.Activations))
	for idx, raw := range record.Activations {
		activation, err := parseImportActivation(raw)
		if err != nil {
			return storage.ImportLicense{}, fmt.Errorf("activations[%d]: %w", idx, err)
		}
		if _, dup := seen[activation.Fingerprint]; dup {
			return storage.ImportLicense{}, fmt.Errorf("activations[%d]: fingerprint is listed twice", idx)
		}
		seen[activation.Fingerprint] = struct{}{}
		license.Activations = append(license.Activations, activation)
	}

	return license, nil
}

func parseImportActivation(raw licenseTransferActivation) (storage.ImportActivation, error) {
	fingerprint := strings.TrimSpace(raw.Fingerprint)
	if err := requireField(fingerprint, "fingerprint"); err != nil {
		return storage.ImportActivation{}, err
	}
	if err := validateFieldLength(fingerprint, "fingerprint", maxFingerprintLength); err != nil {
		return storage.ImportActivation{}, err
	}
	if strings.ContainsRune(fingerprint, 0) {
		return storage.ImportActivation{}, fmt.Errorf("fingerprint must not contain NUL (U+0000) characters")
	}

	activation := storage.ImportActivation{Fingerprint: fingerprint, Metadata: raw.Metadata}
	if activation.Metadata == nil {
		activation.Metadata = map[string]any{}
	}
	if err := validateMetadata(activation.Metadata); err != nil {
		return storage.ImportActivation{}, err
	}
	if err := rejectNULInJSON(activation.Metadata, "metadata"); err != nil {
		return storage.ImportActivation{}, err
	}

	var err error
	if activation.ActivatedAt, err = parseImportTime(raw.ActivatedAt, "activated_at"); err != nil {
		return storage.ImportActivation{}, err
	}
	if activation.LastValidatedAt, err = parseImportTime(raw.LastValidatedAt, "last_validated_at"); err != nil {
		return storage.ImportActivation{}, err
	}

	return activation, nil
}

func parseImportTime(raw *string, field string) (*time.Time, error) {
	if raw == nil {
		return nil, nil
	}
	parsed, err := parseOptionalRFC3339(*raw)
	if err != nil {
		return nil, fmt.Errorf("%s must be an RFC3339 timestamp, e.g. 2026-01-31T12:00:00Z", field)
	}
	return parsed, nil
}

// rejectNULInJSON refuses U+0000 in any string or key. PostgreSQL cannot store it in TEXT or JSONB, so
// without this check a dry run would pass and the real import would then fail.
func rejectNULInJSON(value any, label string) error {
	var walk func(v any) bool
	walk = func(v any) bool {
		switch typed := v.(type) {
		case string:
			return strings.ContainsRune(typed, 0)
		case map[string]any:
			for k, item := range typed {
				if strings.ContainsRune(k, 0) || walk(item) {
					return true
				}
			}
		case []any:
			for _, item := range typed {
				if walk(item) {
					return true
				}
			}
		}
		return false
	}
	if m, ok := value.(map[string]any); ok && m != nil && walk(m) {
		return fmt.Errorf("%s must not contain NUL (U+0000) characters", label)
	}
	return nil
}

// parseDryRunQuery reads ?dry_run strictly. r.URL.Query() silently drops pairs it cannot parse, which
// would turn a mistyped dry run (say dry_run=%zz) into a real import, so a malformed query is refused.
// No dry_run parameter at all means a real import.
func parseDryRunQuery(r *http.Request) (bool, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return false, fmt.Errorf("invalid query string: %v", err)
	}
	raw, present := values["dry_run"]
	if !present {
		return false, nil
	}
	if len(raw) != 1 {
		return false, fmt.Errorf("dry_run must be given once")
	}
	value, err := strconv.ParseBool(strings.TrimSpace(raw[0]))
	if err != nil {
		return false, fmt.Errorf("dry_run must be true or false")
	}
	return value, nil
}
