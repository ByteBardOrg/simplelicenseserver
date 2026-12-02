package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	licensedomain "simple-license-server/internal/domain/license"
)

// ImportActivation is a device seat carried over with an imported license.
type ImportActivation struct {
	Fingerprint     string
	Metadata        map[string]any
	ActivatedAt     *time.Time
	LastValidatedAt *time.Time
}

// ImportLicense is one license to create with a caller-chosen key, e.g. one migrated from another
// licensing provider. Unlike GenerateLicense, nothing is derived from the slug policy except the
// defaults for MaxActivations and Attributes: the expiry and timestamps are taken as given.
type ImportLicense struct {
	Key     string
	Slug    string
	Revoked bool
	// MaxActivations nil means the slug's current max_activations.
	MaxActivations *int
	// ExpiresAt nil means the license never expires.
	ExpiresAt   *time.Time
	CreatedAt   *time.Time
	ActivatedAt *time.Time
	RevokedAt   *time.Time
	Metadata    map[string]any
	// Attributes nil means a snapshot of the slug's attributes, as for generated licenses.
	Attributes  map[string]any
	Activations []ImportActivation

	// importedAt is the import's single "now", set by resolveImportTimes; it fills revoked_at when omitted.
	importedAt *time.Time
}

type ImportLicensesParams struct {
	Licenses []ImportLicense
	// DryRun runs every check and reports what would happen, without writing anything.
	DryRun bool
}

// ImportIssue points at one license in the import by its position.
type ImportIssue struct {
	Index      int
	LicenseKey string
	Message    string
}

type ImportLicensesResult struct {
	// Imported counts the licenses created (or, for a dry run, that would be created).
	Imported int
	// Skipped lists licenses whose key already exists. They are left untouched, so an import can be re-run.
	Skipped []ImportIssue
	// Errors lists problems that stopped the import. When it is non-empty nothing was written.
	Errors []ImportIssue
}

type ExportedActivation struct {
	Fingerprint     string
	Metadata        map[string]any
	ActivatedAt     time.Time
	LastValidatedAt *time.Time
}

type ExportedLicense struct {
	Key            string
	Slug           string
	Status         string
	MaxActivations int
	ExpiresAt      *time.Time
	CreatedAt      time.Time
	ActivatedAt    *time.Time
	RevokedAt      *time.Time
	Metadata       map[string]any
	Attributes     map[string]any
	Activations    []ExportedActivation
}

type importSlug struct {
	ID             int64
	MaxActivations int
	Attributes     map[string]any
}

// ImportLicenses creates licenses with the given keys in a single transaction. Every license is checked
// first; if any has an error, nothing is written and all errors are returned.
func (s *Store) ImportLicenses(ctx context.Context, params ImportLicensesParams) (ImportLicensesResult, error) {
	result := ImportLicensesResult{Skipped: []ImportIssue{}, Errors: []ImportIssue{}}
	if len(params.Licenses) == 0 {
		return result, nil
	}

	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ImportLicensesResult{}, fmt.Errorf("begin import licenses tx: %w", err)
	}
	defer tx.Rollback(ctx)

	slugs, err := loadImportSlugs(ctx, tx, params.Licenses)
	if err != nil {
		return ImportLicensesResult{}, err
	}

	existing, err := loadExistingLicenseKeys(ctx, tx, params.Licenses)
	if err != nil {
		return ImportLicensesResult{}, err
	}

	toInsert := make([]int, 0, len(params.Licenses))
	for idx, license := range params.Licenses {
		// An existing key is skipped before its slug is checked, so re-importing an export works even
		// for licenses whose slug has since been archived.
		if _, ok := existing[license.Key]; ok {
			result.Skipped = append(result.Skipped, ImportIssue{Index: idx, LicenseKey: license.Key, Message: "license key already exists"})
			continue
		}
		if _, ok := slugs[license.Slug]; !ok {
			result.Errors = append(result.Errors, ImportIssue{
				Index:      idx,
				LicenseKey: license.Key,
				Message:    fmt.Sprintf("slug %q not found; create it before importing", license.Slug),
			})
			continue
		}
		toInsert = append(toInsert, idx)
	}

	if len(result.Errors) > 0 {
		return result, nil
	}
	if params.DryRun || len(toInsert) == 0 {
		result.Imported = len(toInsert)
		return result, nil
	}

	licenses := resolveImportTimes(params.Licenses, toInsert, time.Now().UTC())

	licenseIDs, err := insertImportedLicenses(ctx, tx, licenses, toInsert, slugs)
	if err != nil {
		return ImportLicensesResult{}, err
	}

	if err := insertImportedActivations(ctx, tx, licenses, toInsert, licenseIDs); err != nil {
		return ImportLicensesResult{}, err
	}

	for i, idx := range toInsert {
		if licenseIDs[i] == "" {
			// Another request created this key after we checked; treat it like any other existing key.
			result.Skipped = append(result.Skipped, ImportIssue{Index: idx, LicenseKey: params.Licenses[idx].Key, Message: "license key already exists"})
			continue
		}
		result.Imported++
	}

	if err := tx.Commit(ctx); err != nil {
		return ImportLicensesResult{}, fmt.Errorf("commit import licenses tx: %w", err)
	}

	return result, nil
}

func loadImportSlugs(ctx context.Context, tx pgx.Tx, licenses []ImportLicense) (map[string]importSlug, error) {
	names := make([]string, 0)
	seen := make(map[string]struct{})
	for _, license := range licenses {
		if _, ok := seen[license.Slug]; ok {
			continue
		}
		seen[license.Slug] = struct{}{}
		names = append(names, license.Slug)
	}

	rows, err := tx.Query(ctx, `
		SELECT id, name, max_activations, attributes
		FROM slugs
		WHERE name = ANY($1)
		  AND deleted_at IS NULL
	`, names)
	if err != nil {
		return nil, fmt.Errorf("load import slugs: %w", err)
	}
	defer rows.Close()

	slugs := make(map[string]importSlug, len(names))
	for rows.Next() {
		var (
			slug       importSlug
			name       string
			attributes []byte
		)
		if err := rows.Scan(&slug.ID, &name, &slug.MaxActivations, &attributes); err != nil {
			return nil, fmt.Errorf("scan import slug: %w", err)
		}
		slug.Attributes = map[string]any{}
		if len(attributes) > 0 {
			if slug.Attributes, err = decodeJSONObject(attributes); err != nil {
				return nil, fmt.Errorf("decode slug attributes: %w", err)
			}
		}
		slugs[name] = slug
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate import slugs: %w", err)
	}

	return slugs, nil
}

func loadExistingLicenseKeys(ctx context.Context, tx pgx.Tx, licenses []ImportLicense) (map[string]struct{}, error) {
	keys := make([]string, 0, len(licenses))
	for _, license := range licenses {
		keys = append(keys, license.Key)
	}

	rows, err := tx.Query(ctx, `SELECT key FROM licenses WHERE key = ANY($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("load existing license keys: %w", err)
	}
	defer rows.Close()

	existing := make(map[string]struct{})
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan existing license key: %w", err)
		}
		existing[key] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate existing license keys: %w", err)
	}

	return existing, nil
}

// insertImportedLicenses returns the new license IDs in toInsert order; an empty ID means the key
// already existed (ON CONFLICT DO NOTHING) and the license was not created.
func insertImportedLicenses(ctx context.Context, tx pgx.Tx, licenses []ImportLicense, toInsert []int, slugs map[string]importSlug) ([]string, error) {
	batch := &pgx.Batch{}
	for _, idx := range toInsert {
		license := licenses[idx]
		slug := slugs[license.Slug]

		maxActivations := slug.MaxActivations
		if license.MaxActivations != nil {
			maxActivations = *license.MaxActivations
		}
		if _, err := licensedomain.NewMaxActivations(maxActivations); err != nil {
			return nil, fmt.Errorf("license %d: %w", idx, err)
		}

		attributes := license.Attributes
		if attributes == nil {
			attributes = slug.Attributes
		}

		metadataJSON, err := metadataToJSON(license.Metadata)
		if err != nil {
			return nil, err
		}
		attributesJSON, err := metadataToJSON(attributes)
		if err != nil {
			return nil, fmt.Errorf("marshal attributes: %w", err)
		}

		status := string(licensedomain.StatusForSeats(len(license.Activations)))
		var revokedAt *time.Time
		if license.Revoked {
			status = string(licensedomain.StatusRevoked)
			revokedAt = license.RevokedAt
			if revokedAt == nil {
				revokedAt = license.importedAt
			}
		}

		batch.Queue(`
			INSERT INTO licenses (key, slug_id, status, metadata, attributes, expires_at, max_activations, created_at, activated_at, revoked_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE($8::timestamptz, NOW()), $9, $10)
			ON CONFLICT (key) DO NOTHING
			RETURNING id
		`, license.Key, slug.ID, status, metadataJSON, attributesJSON, license.ExpiresAt, maxActivations,
			license.CreatedAt, importActivatedAt(license), revokedAt)
	}

	results := tx.SendBatch(ctx, batch)
	ids := make([]string, len(toInsert))
	for i := range toInsert {
		var id string
		if err := results.QueryRow().Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			results.Close()
			return nil, fmt.Errorf("insert imported license: %w", err)
		}
		ids[i] = id
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("insert imported licenses: %w", err)
	}

	return ids, nil
}

// resolveImportTimes returns a copy of licenses in which every omitted seat activation time, for the
// licenses about to be inserted, is set to now. Each seat's time is decided once, so the seat row and the
// license's activated_at (the earliest seat) always agree. Explicit times are kept as given.
func resolveImportTimes(licenses []ImportLicense, toInsert []int, now time.Time) []ImportLicense {
	out := make([]ImportLicense, len(licenses))
	copy(out, licenses)
	for _, idx := range toInsert {
		license := out[idx]
		license.importedAt = &now
		activations := make([]ImportActivation, len(license.Activations))
		for i, activation := range license.Activations {
			if activation.ActivatedAt == nil {
				activation.ActivatedAt = &now
			}
			activations[i] = activation
		}
		license.Activations = activations
		out[idx] = license
	}
	return out
}

// importActivatedAt is the given first-activation time, or else the earliest seat's. It expects seat times
// already resolved by resolveImportTimes.
func importActivatedAt(license ImportLicense) *time.Time {
	if license.ActivatedAt != nil {
		return license.ActivatedAt
	}

	var earliest *time.Time
	for _, activation := range license.Activations {
		if activation.ActivatedAt != nil && (earliest == nil || activation.ActivatedAt.Before(*earliest)) {
			earliest = activation.ActivatedAt
		}
	}
	return earliest
}

func insertImportedActivations(ctx context.Context, tx pgx.Tx, licenses []ImportLicense, toInsert []int, licenseIDs []string) error {
	batch := &pgx.Batch{}
	for i, idx := range toInsert {
		if licenseIDs[i] == "" {
			continue
		}
		for _, activation := range licenses[idx].Activations {
			metadataJSON, err := metadataToJSON(activation.Metadata)
			if err != nil {
				return err
			}
			batch.Queue(`
				INSERT INTO activations (license_id, fingerprint, metadata, created_at, last_validated_at)
				VALUES ($1, $2, $3, COALESCE($4::timestamptz, NOW()), $5)
			`, licenseIDs[i], activation.Fingerprint, metadataJSON, activation.ActivatedAt, activation.LastValidatedAt)
		}
	}

	if batch.Len() == 0 {
		return nil
	}

	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("insert imported activations: %w", err)
	}

	return nil
}

// ExportLicenses returns every license with its active seats, oldest first, read from one snapshot.
func (s *Store) ExportLicenses(ctx context.Context) ([]ExportedLicense, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin export licenses tx: %w", err)
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT l.id, l.key, s.name, l.status, l.max_activations, l.expires_at, l.created_at,
		       l.activated_at, l.revoked_at, l.metadata, l.attributes
		FROM licenses l
		JOIN slugs s ON s.id = l.slug_id
		ORDER BY l.created_at ASC, l.id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("export licenses: %w", err)
	}

	licenses := make([]ExportedLicense, 0)
	positions := make(map[string]int)
	for rows.Next() {
		var (
			id             string
			license        ExportedLicense
			expiresAt      sql.NullTime
			activatedAt    sql.NullTime
			revokedAt      sql.NullTime
			metadataJSON   []byte
			attributesJSON []byte
		)
		if err := rows.Scan(&id, &license.Key, &license.Slug, &license.Status, &license.MaxActivations, &expiresAt,
			&license.CreatedAt, &activatedAt, &revokedAt, &metadataJSON, &attributesJSON); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan exported license: %w", err)
		}
		license.CreatedAt = license.CreatedAt.UTC()
		license.ExpiresAt = utcTimePtr(expiresAt)
		license.ActivatedAt = utcTimePtr(activatedAt)
		license.RevokedAt = utcTimePtr(revokedAt)
		if license.Metadata, err = decodeJSONObject(metadataJSON); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode exported license metadata: %w", err)
		}
		if license.Attributes, err = decodeJSONObject(attributesJSON); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode exported license attributes: %w", err)
		}
		license.Activations = []ExportedActivation{}

		positions[id] = len(licenses)
		licenses = append(licenses, license)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate exported licenses: %w", err)
	}

	activationRows, err := tx.Query(ctx, `
		SELECT license_id, fingerprint, metadata, created_at, last_validated_at
		FROM activations
		WHERE deactivated_at IS NULL
		ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("export activations: %w", err)
	}
	defer activationRows.Close()

	for activationRows.Next() {
		var (
			licenseID       string
			activation      ExportedActivation
			metadataJSON    []byte
			lastValidatedAt sql.NullTime
		)
		if err := activationRows.Scan(&licenseID, &activation.Fingerprint, &metadataJSON, &activation.ActivatedAt, &lastValidatedAt); err != nil {
			return nil, fmt.Errorf("scan exported activation: %w", err)
		}
		position, ok := positions[licenseID]
		if !ok {
			continue
		}
		activation.ActivatedAt = activation.ActivatedAt.UTC()
		activation.LastValidatedAt = utcTimePtr(lastValidatedAt)
		if activation.Metadata, err = decodeJSONObject(metadataJSON); err != nil {
			return nil, fmt.Errorf("decode exported activation metadata: %w", err)
		}
		licenses[position].Activations = append(licenses[position].Activations, activation)
	}
	if err := activationRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate exported activations: %w", err)
	}

	return licenses, nil
}

func utcTimePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	v := value.Time.UTC()
	return &v
}

// decodeJSONObject decodes a stored JSON object with numbers as json.Number, so integers beyond 2^53
// (such as order IDs in metadata) are exported and copied exactly rather than rounded through float64.
func decodeJSONObject(raw []byte) (map[string]any, error) {
	out := map[string]any{}
	if len(raw) == 0 {
		return out, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}
