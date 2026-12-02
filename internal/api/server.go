package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	slugdomain "simple-license-server/internal/domain/slug"
	"simple-license-server/internal/storage"

	"golang.org/x/crypto/bcrypt"
)

const (
	maxBodyBytes            = 1 << 20
	maxSlugLength           = 128
	maxLicenseKeyLength     = 128
	maxFingerprintLength    = 256
	maxReasonLength         = 256
	maxIdempotencyKeyLength = 255
	maxMetadataEntries      = 64
	maxMetadataDepth        = 5
	maxMetadataNodes        = 512
	maxAPIKeyNameLength     = 128
	maxSigningKeyNameLength = 128
	maxWebhookNameLength    = 128
	maxWebhookURLLength     = 2048
	maxSearchQueryLength    = 256
	maxProductLength        = 128
	maxListPageSize         = 100
	generateEndpointKey     = "/generate" // idempotency namespace stored in the database; not the route path
)

const (
	webhookEventLicenseGenerated        = "license.generated"
	webhookEventLicenseActivated        = "license.activated"
	webhookEventLicenseDeactivated      = "license.deactivated"
	webhookEventLicenseValidated        = "license.validated"
	webhookEventLicenseValidationFailed = "license.validation_failed"
	webhookEventLicenseRevoked          = "license.revoked"
	webhookEventLicenseUpdated          = "license.updated"
)

var supportedWebhookEvents = []string{
	webhookEventLicenseGenerated,
	webhookEventLicenseActivated,
	webhookEventLicenseDeactivated,
	webhookEventLicenseValidated,
	webhookEventLicenseValidationFailed,
	webhookEventLicenseRevoked,
	webhookEventLicenseUpdated,
}

var supportedWebhookEventSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(supportedWebhookEvents))
	for _, event := range supportedWebhookEvents {
		m[event] = struct{}{}
	}
	return m
}()

var supportedWebhookEventOrder = func() map[string]int {
	m := make(map[string]int, len(supportedWebhookEvents))
	for idx, event := range supportedWebhookEvents {
		m[event] = idx
	}
	return m
}()

type Server struct {
	service                licenseService
	logger                 *slog.Logger
	managementAPIKeyHashes [][]byte
	requestTimeout         time.Duration
	rateLimiter            *ipRateLimiter
	authLimiter            *authFailureLimiter
	verifiedKeysMu         sync.RWMutex
	verifiedKeys           [][]byte
	clientIPHeader         string
	uiEnabled              bool
	uiDistDir              string
	offlineSigningKey      string
	offlineTokenIssuer     string
	offlineTokenAudience   string
}

type Options struct {
	RequestTimeout        time.Duration
	UIEnabled             bool
	UIDistDir             string
	RateLimitEnabled      bool
	RateLimitGlobalRPS    float64
	RateLimitGlobalBurst  int
	RateLimitPerIPRPS     float64
	RateLimitPerIPBurst   int
	RateLimitIPTTL        time.Duration
	RateLimitMaxIPEntries int
	// ClientIPHeader names the header the client IP is read from, e.g. "CF-Connecting-IP".
	// Empty means the TCP peer address. See clientIPFromRequest.
	ClientIPHeader string
	// AuthFailureMaxAttempts wrong keys per IP within AuthFailureWindow lock that IP out of
	// key-protected routes until the window ends. 0 disables the lockout.
	AuthFailureMaxAttempts int
	AuthFailureWindow      time.Duration
	OfflineSigningKey      string
	OfflineTokenIssuer     string
	OfflineTokenAudience   string
}

func DefaultOptions() Options {
	return Options{
		RequestTimeout:         15 * time.Second,
		UIEnabled:              false,
		UIDistDir:              "/app/ui",
		RateLimitEnabled:       true,
		RateLimitGlobalRPS:     0,
		RateLimitGlobalBurst:   0,
		RateLimitPerIPRPS:      20,
		RateLimitPerIPBurst:    40,
		RateLimitIPTTL:         10 * time.Minute,
		RateLimitMaxIPEntries:  10000,
		AuthFailureMaxAttempts: 10,
		AuthFailureWindow:      15 * time.Minute,
		OfflineTokenIssuer:     "simple-license-server",
	}
}

type licenseService interface {
	Ping(ctx context.Context) error
	EnqueueWebhookEvent(ctx context.Context, eventType string, payload map[string]any) error
	IsAuthorizedServerAPIKey(ctx context.Context, candidate string) (bool, error)
	GenerateLicenseIdempotent(ctx context.Context, endpoint, idemKey, requestHash, slugName string, metadata map[string]any) (storage.GeneratedLicense, json.RawMessage, bool, error)
	GenerateLicense(ctx context.Context, slugName string, metadata map[string]any) (storage.GeneratedLicense, error)
	ListLicenses(ctx context.Context, params storage.LicenseListParams) (storage.LicenseListResult, error)
	RevokeLicense(ctx context.Context, licenseKey string) (storage.RevokeResult, error)
	ActivateLicense(ctx context.Context, licenseKey, fingerprint string, metadata map[string]any) (storage.ActivationResult, error)
	ValidateLicense(ctx context.Context, licenseKey, fingerprint string) (storage.ValidationResult, error)
	DeactivateLicense(ctx context.Context, licenseKey, fingerprint, reason string) (storage.DeactivationResult, error)
	ListSlugs(ctx context.Context, includeArchived bool) ([]storage.SlugRecord, error)
	GetSlugByName(ctx context.Context, name string) (storage.SlugRecord, error)
	CreateSlug(ctx context.Context, params storage.CreateSlugParams) (storage.SlugRecord, error)
	UpdateSlugByName(ctx context.Context, name string, params storage.UpdateSlugParams) (storage.SlugRecord, error)
	DeleteSlugByName(ctx context.Context, name string) error
	ListAPIKeys(ctx context.Context) ([]storage.APIKeyRecord, error)
	CreateAPIKey(ctx context.Context, params storage.CreateAPIKeyParams) (storage.CreatedAPIKey, error)
	RevokeAPIKey(ctx context.Context, id int64) (storage.APIKeyRecord, error)
	ListWebhookEndpoints(ctx context.Context) ([]storage.WebhookEndpoint, error)
	ListWebhookDeliveries(ctx context.Context, limit int) ([]storage.WebhookDeliveryLog, error)
	CreateWebhookEndpoint(ctx context.Context, params storage.CreateWebhookEndpointParams) (storage.WebhookEndpoint, error)
	UpdateWebhookEndpoint(ctx context.Context, id int64, params storage.UpdateWebhookEndpointParams) (storage.WebhookEndpoint, error)
	DeleteWebhookEndpoint(ctx context.Context, id int64) error
	RotateWebhookSecret(ctx context.Context, id int64) (string, error)
	ListSigningKeys(ctx context.Context) ([]storage.SigningKeyRecord, error)
	ListPublicSigningKeys(ctx context.Context) ([]storage.SigningKeyRecord, error)
	GetActiveSigningKey(ctx context.Context) (storage.SigningKeyRecord, error)
	CreateSigningKey(ctx context.Context, params storage.CreateSigningKeyParams) (storage.SigningKeyRecord, error)
	ActivateSigningKey(ctx context.Context, id int64) (storage.SigningKeyRecord, error)
	RetireSigningKey(ctx context.Context, id int64) (storage.SigningKeyRecord, error)
	GetLicense(ctx context.Context, licenseID string) (storage.LicenseDetail, error)
	UpdateLicense(ctx context.Context, licenseID string, params storage.UpdateLicenseParams) (storage.UpdatedLicense, error)
	RemoveActivation(ctx context.Context, licenseID string, activationID int64) (storage.RemovedActivation, error)
	ImportLicenses(ctx context.Context, params storage.ImportLicensesParams) (storage.ImportLicensesResult, error)
	ExportLicenses(ctx context.Context) ([]storage.ExportedLicense, error)
}

func NewServer(service licenseService, logger *slog.Logger, managementAPIKeys map[string]struct{}, requestTimeout time.Duration) *Server {
	opts := DefaultOptions()
	opts.RequestTimeout = requestTimeout
	return NewServerWithOptions(service, logger, managementAPIKeys, opts)
}

func NewServerWithOptions(service licenseService, logger *slog.Logger, managementAPIKeys map[string]struct{}, opts Options) *Server {
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = DefaultOptions().RequestTimeout
	}

	if opts.RateLimitPerIPRPS <= 0 {
		opts.RateLimitPerIPRPS = DefaultOptions().RateLimitPerIPRPS
	}

	if opts.RateLimitPerIPBurst <= 0 {
		opts.RateLimitPerIPBurst = DefaultOptions().RateLimitPerIPBurst
	}

	if opts.RateLimitIPTTL <= 0 {
		opts.RateLimitIPTTL = DefaultOptions().RateLimitIPTTL
	}

	if opts.RateLimitMaxIPEntries <= 0 {
		opts.RateLimitMaxIPEntries = DefaultOptions().RateLimitMaxIPEntries
	}

	if strings.TrimSpace(opts.UIDistDir) == "" {
		opts.UIDistDir = DefaultOptions().UIDistDir
	}
	if strings.TrimSpace(opts.OfflineTokenIssuer) == "" {
		opts.OfflineTokenIssuer = DefaultOptions().OfflineTokenIssuer
	}

	return &Server{
		service:                service,
		logger:                 logger,
		managementAPIKeyHashes: hashManagementAPIKeys(managementAPIKeys),
		requestTimeout:         opts.RequestTimeout,
		uiEnabled:              opts.UIEnabled,
		uiDistDir:              opts.UIDistDir,
		offlineSigningKey:      strings.TrimSpace(opts.OfflineSigningKey),
		offlineTokenIssuer:     strings.TrimSpace(opts.OfflineTokenIssuer),
		offlineTokenAudience:   strings.TrimSpace(opts.OfflineTokenAudience),
		clientIPHeader:         strings.TrimSpace(opts.ClientIPHeader),
		authLimiter:            newAuthFailureLimiter(opts.AuthFailureMaxAttempts, opts.AuthFailureWindow, opts.RateLimitMaxIPEntries),
		rateLimiter: newIPRateLimiter(rateLimiterConfig{
			enabled:      opts.RateLimitEnabled,
			globalRPS:    opts.RateLimitGlobalRPS,
			globalBurst:  opts.RateLimitGlobalBurst,
			perIPRPS:     opts.RateLimitPerIPRPS,
			perIPBurst:   opts.RateLimitPerIPBurst,
			ipTTL:        opts.RateLimitIPTTL,
			maxIPEntries: opts.RateLimitMaxIPEntries,
		}),
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealthz)
	// Provisioning: called from the operator's backend with a server API key.
	mux.Handle("POST /api/v1/generate", s.requireProvisioningKey(http.HandlerFunc(s.handleGenerate)))
	mux.Handle("POST /api/v1/revoke", s.requireProvisioningKey(http.HandlerFunc(s.handleRevoke)))
	// Public: called from customer apps. The license key is the credential.
	mux.HandleFunc("POST /api/v1/activate", s.handleActivate)
	mux.HandleFunc("POST /api/v1/validate", s.handleValidate)
	mux.HandleFunc("POST /api/v1/deactivate", s.handleDeactivate)
	mux.Handle("GET /management/slugs", s.requireManagementKey(http.HandlerFunc(s.handleListSlugs)))
	mux.Handle("POST /management/slugs", s.requireManagementKey(http.HandlerFunc(s.handleCreateSlug)))
	mux.Handle("GET /management/slugs/{name}", s.requireManagementKey(http.HandlerFunc(s.handleGetSlug)))
	mux.Handle("PATCH /management/slugs/{name}", s.requireManagementKey(http.HandlerFunc(s.handleUpdateSlug)))
	mux.Handle("DELETE /management/slugs/{name}", s.requireManagementKey(http.HandlerFunc(s.handleDeleteSlug)))
	mux.Handle("GET /management/api-keys", s.requireManagementKey(http.HandlerFunc(s.handleListAPIKeys)))
	mux.Handle("POST /management/api-keys", s.requireManagementKey(http.HandlerFunc(s.handleCreateAPIKey)))
	mux.Handle("POST /management/api-keys/{id}/revoke", s.requireManagementKey(http.HandlerFunc(s.handleRevokeAPIKey)))
	mux.Handle("GET /management/licenses", s.requireManagementKey(http.HandlerFunc(s.handleListLicenses)))
	mux.Handle("GET /management/licenses/export", s.requireManagementKey(http.HandlerFunc(s.handleExportLicenses)))
	mux.Handle("POST /management/licenses/import", s.requireManagementKey(http.HandlerFunc(s.handleImportLicenses)))
	mux.Handle("GET /management/licenses/{id}", s.requireManagementKey(http.HandlerFunc(s.handleGetLicense)))
	mux.Handle("PATCH /management/licenses/{id}", s.requireManagementKey(http.HandlerFunc(s.handleUpdateLicense)))
	mux.Handle("DELETE /management/licenses/{id}/activations/{activationID}", s.requireManagementKey(http.HandlerFunc(s.handleRemoveActivation)))
	mux.Handle("GET /management/webhooks", s.requireManagementKey(http.HandlerFunc(s.handleListWebhooks)))
	mux.Handle("GET /management/webhooks/deliveries", s.requireManagementKey(http.HandlerFunc(s.handleListWebhookDeliveries)))
	mux.Handle("POST /management/webhooks", s.requireManagementKey(http.HandlerFunc(s.handleCreateWebhook)))
	mux.Handle("PATCH /management/webhooks/{id}", s.requireManagementKey(http.HandlerFunc(s.handleUpdateWebhook)))
	mux.Handle("DELETE /management/webhooks/{id}", s.requireManagementKey(http.HandlerFunc(s.handleDeleteWebhook)))
	mux.Handle("POST /management/webhooks/{id}/rotate-secret", s.requireManagementKey(http.HandlerFunc(s.handleRotateWebhookSecret)))
	mux.Handle("GET /management/offline/signing-keys", s.requireManagementKey(http.HandlerFunc(s.handleListSigningKeys)))
	mux.Handle("POST /management/offline/signing-keys", s.requireManagementKey(http.HandlerFunc(s.handleCreateSigningKey)))
	mux.Handle("POST /management/offline/signing-keys/{id}/activate", s.requireManagementKey(http.HandlerFunc(s.handleActivateSigningKey)))
	mux.Handle("POST /management/offline/signing-keys/{id}/retire", s.requireManagementKey(http.HandlerFunc(s.handleRetireSigningKey)))
	mux.Handle("GET /management/offline/public-keys", s.requireManagementKey(http.HandlerFunc(s.handleListPublicSigningKeys)))

	if s.uiEnabled {
		s.registerUIRoutes(mux)
	}

	handler := s.requestTimeoutMiddleware(mux)
	handler = s.rateLimitMiddleware(handler)
	handler = s.loggingMiddleware(handler)
	handler = s.recoverMiddleware(handler)
	handler = s.securityHeadersMiddleware(handler)

	return handler
}

type errorResponse struct {
	Error string `json:"error"`
}

func (s *Server) requireProvisioningKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiKey := extractAPIKey(r)
		if apiKey == "" {
			writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "missing API key"})
			return
		}
		if s.rejectLockedOut(w, r) {
			return
		}

		// Server keys are a cheap indexed lookup; only fall back to the bcrypt management check.
		authorized, err := s.service.IsAuthorizedServerAPIKey(r.Context(), apiKey)
		if err != nil {
			s.writeUnexpectedError(w, "failed provisioning api key auth", err)
			return
		}
		if !authorized {
			authorized = s.isAuthorizedManagementKey(apiKey)
		}

		if !authorized {
			s.authLimiter.recordFailure(s.clientIP(r), time.Now())
			writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "invalid API key"})
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireManagementKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiKey := extractAPIKey(r)
		if apiKey == "" {
			writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "missing API key"})
			return
		}

		if s.rejectLockedOut(w, r) {
			return
		}

		if !s.isAuthorizedManagementKey(apiKey) {
			s.authLimiter.recordFailure(s.clientIP(r), time.Now())
			writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "invalid API key"})
			return
		}

		next.ServeHTTP(w, r)
	})
}

// rejectLockedOut answers 429 when the client has sent too many wrong keys recently. A locked-out
// client is refused even with a correct key, so guessing can't continue during the lockout.
func (s *Server) rejectLockedOut(w http.ResponseWriter, r *http.Request) bool {
	wait := s.authLimiter.blockedFor(s.clientIP(r), time.Now())
	if wait <= 0 {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "too many failed authentication attempts; try again later"})
	return true
}

func (s *Server) clientIP(r *http.Request) string {
	return clientIPFromRequest(r, s.clientIPHeader)
}

func (s *Server) isAuthorizedManagementKey(candidate string) bool {
	if strings.TrimSpace(candidate) == "" {
		return false
	}

	// bcrypt costs ~200ms of CPU per comparison. Once a key has passed bcrypt, keep that key and
	// accept later requests with a constant-time comparison instead. Only keys that verified are
	// kept, so the list never grows past the number of configured management keys. No fast hash of
	// the key is ever computed or stored.
	presented := []byte(candidate)
	s.verifiedKeysMu.RLock()
	for _, known := range s.verifiedKeys {
		if subtle.ConstantTimeCompare(known, presented) == 1 {
			s.verifiedKeysMu.RUnlock()
			return true
		}
	}
	s.verifiedKeysMu.RUnlock()

	for _, keyHash := range s.managementAPIKeyHashes {
		if err := bcrypt.CompareHashAndPassword(keyHash, presented); err == nil {
			s.rememberVerifiedKey(presented)
			return true
		}
	}

	return false
}

func (s *Server) rememberVerifiedKey(key []byte) {
	s.verifiedKeysMu.Lock()
	defer s.verifiedKeysMu.Unlock()
	for _, known := range s.verifiedKeys {
		if subtle.ConstantTimeCompare(known, key) == 1 {
			return
		}
	}
	s.verifiedKeys = append(s.verifiedKeys, append([]byte(nil), key...))
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(ww, r)
		s.logger.Info("http_request",
			"method", r.Method,
			"path", r.URL.Path,
			"client_ip", s.clientIP(r),
			"status", ww.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic recovered", "panic", rec)
				writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requestTimeoutMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		class, limited := rateLimitClass(r.URL.Path)
		if limited && !s.rateLimiter.allow(class+"|"+s.clientIP(r)) {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "rate limit exceeded"})
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		if strings.HasPrefix(r.URL.Path, "/ui") {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'")
		} else {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) registerUIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /ui", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ui/", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /ui/", s.handleUISPA)
}

func (s *Server) handleUISPA(w http.ResponseWriter, r *http.Request) {
	if !s.uiEnabled {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: "not found"})
		return
	}

	// os.Root confines every file operation below to uiDistDir, including
	// symlink targets. Unlike a lexical filepath.Abs/Rel check, it cannot be
	// escaped by a symlink placed inside the dist directory.
	uiRoot, err := os.OpenRoot(s.uiDistDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, errorResponse{Error: "ui not found; build frontend assets first"})
			return
		}
		s.logger.Error("open UI dist directory failed", "error", err, "dir", s.uiDistDir)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "ui asset root unavailable"})
		return
	}
	defer uiRoot.Close()

	requested := strings.TrimPrefix(r.URL.Path, "/ui/")
	name := strings.TrimPrefix(path.Clean("/"+requested), "/")
	if name == "" {
		name = "index.html"
	}

	info, err := uiRoot.Stat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logger.Warn("UI asset lookup failed", "error", err, "path", name)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "ui asset lookup failed"})
		return
	}
	if err != nil || info.IsDir() {
		// SPA fallback: unknown routes and directories serve index.html.
		name = "index.html"
	}

	// ServeFileFS keeps the old ServeFile behaviour (.. guard, index.html
	// redirect, ranges, content types) but opens through the confined root.
	http.ServeFileFS(w, r, uiRoot.FS(), name)
}

func (s *Server) writeUnexpectedError(w http.ResponseWriter, logMsg string, err error) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		s.logger.Warn(logMsg, "error", err, "timeout", true)
		writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "request timed out"})
	case errors.Is(err, context.Canceled):
		s.logger.Warn(logMsg, "error", err, "canceled", true)
		writeJSON(w, http.StatusRequestTimeout, errorResponse{Error: "request canceled"})
	default:
		s.logger.Error(logMsg, "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
	}
}

func (s *Server) emitWebhookEvent(ctx context.Context, eventType string, payload map[string]any) {
	if err := s.service.EnqueueWebhookEvent(ctx, eventType, payload); err != nil {
		s.logger.Error("failed to enqueue webhook event", "event_type", eventType, "error", err)
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(statusCode int) {
	w.status = statusCode
	w.ResponseWriter.WriteHeader(statusCode)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"error":"internal error"}`+"\n", http.StatusInternalServerError)
		return
	}

	writeRawJSON(w, status, body)
}

func writeRawJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func decodeJSON(r *http.Request, dst any) error {
	return decodeJSONWithLimit(r, dst, maxBodyBytes, false)
}

// decodeJSONWithLimit is decodeJSON with a body size cap other than maxBodyBytes. With useNumber, numbers
// inside free-form values (map[string]any, []any) decode as json.Number instead of float64, so integers
// beyond 2^53, such as order IDs, are stored exactly as sent.
func decodeJSONWithLimit(r *http.Request, dst any, maxBytes int, useNumber bool) error {
	defer r.Body.Close()

	if err := requireJSONContentType(r.Header.Get("Content-Type")); err != nil {
		return err
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, int64(maxBytes)+1))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}

	if len(body) == 0 {
		return fmt.Errorf("request body is required")
	}

	if len(body) > maxBytes {
		return fmt.Errorf("request body exceeds %d bytes", maxBytes)
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if useNumber {
		decoder.UseNumber()
	}

	if err := decoder.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("request body is required")
		}
		return fmt.Errorf("invalid request body: %w", err)
	}

	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("request body must contain a single JSON object")
	}

	return nil
}

func requireJSONContentType(contentType string) error {
	if strings.TrimSpace(contentType) == "" {
		return fmt.Errorf("Content-Type must be application/json")
	}

	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("invalid Content-Type header")
	}

	if !strings.EqualFold(mediaType, "application/json") {
		return fmt.Errorf("Content-Type must be application/json")
	}

	return nil
}

func hashGenerateRequest(req generateRequest) (string, error) {
	canonical := struct {
		Slug     string         `json:"slug"`
		Metadata map[string]any `json:"metadata"`
	}{
		Slug:     req.Slug,
		Metadata: req.Metadata,
	}

	b, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal canonical request: %w", err)
	}

	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func extractAPIKey(r *http.Request) string {
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	if authorization != "" {
		const bearer = "bearer "
		if len(authorization) > len(bearer) && strings.EqualFold(authorization[:len(bearer)], bearer) {
			return strings.TrimSpace(authorization[len(bearer):])
		}
	}

	xAPIKey := strings.TrimSpace(r.Header.Get("X-API-Key"))
	if xAPIKey != "" {
		return xAPIKey
	}

	return ""
}

type requiredField struct {
	name  string
	value string
}

func requireField(value, name string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", name)
	}

	return nil
}

func requireFields(fields ...requiredField) error {
	missing := make([]string, 0, len(fields))
	for _, field := range fields {
		if strings.TrimSpace(field.value) == "" {
			missing = append(missing, field.name)
		}
	}

	if len(missing) == 0 {
		return nil
	}

	if len(missing) == 1 {
		return fmt.Errorf("%s is required", missing[0])
	}

	return fmt.Errorf("%s are required", strings.Join(missing, " and "))
}

func validateFieldLength(value, name string, maxLen int) error {
	if len(value) > maxLen {
		return fmt.Errorf("%s exceeds max length of %d", name, maxLen)
	}

	return nil
}

func validateOptionalFieldLength(value, name string, maxLen int) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}

	return validateFieldLength(trimmed, name, maxLen)
}

func validateSlugName(value string) error {
	_, err := slugdomain.ParseName(value)
	return err
}

func validateMetadata(metadata map[string]any) error {
	return validateJSONMap(metadata, "metadata")
}

func validateAttributes(attributes map[string]any) error {
	return validateJSONMap(attributes, "attributes")
}

func validateJSONMap(values map[string]any, label string) error {
	if values == nil {
		return nil
	}

	if len(values) > maxMetadataEntries {
		return fmt.Errorf("%s exceeds max entries of %d", label, maxMetadataEntries)
	}

	nodes := 0
	for key, value := range values {
		trimmedKey := strings.TrimSpace(key)
		if trimmedKey == "" {
			return fmt.Errorf("%s keys must be non-empty", label)
		}

		if len(trimmedKey) > maxSlugLength {
			return fmt.Errorf("%s key %q exceeds max length of %d", label, trimmedKey, maxSlugLength)
		}

		if err := validateMetadataValue(value, 1, &nodes); err != nil {
			return fmt.Errorf("%s value for key %q invalid: %w", label, trimmedKey, err)
		}
	}

	return nil
}

func validateMetadataValue(value any, depth int, nodes *int) error {
	if depth > maxMetadataDepth {
		return fmt.Errorf("max depth %d exceeded", maxMetadataDepth)
	}

	*nodes = *nodes + 1
	if *nodes > maxMetadataNodes {
		return fmt.Errorf("max node count %d exceeded", maxMetadataNodes)
	}

	switch typed := value.(type) {
	case nil, string, float64, bool, int, int32, int64, uint, uint32, uint64, json.Number:
		return nil
	case []any:
		if len(typed) > maxMetadataEntries {
			return fmt.Errorf("array length exceeds %d", maxMetadataEntries)
		}

		for _, item := range typed {
			if err := validateMetadataValue(item, depth+1, nodes); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		if len(typed) > maxMetadataEntries {
			return fmt.Errorf("object field count exceeds %d", maxMetadataEntries)
		}

		for k, v := range typed {
			trimmed := strings.TrimSpace(k)
			if trimmed == "" {
				return fmt.Errorf("object contains empty key")
			}
			if len(trimmed) > maxSlugLength {
				return fmt.Errorf("object key %q exceeds max length %d", trimmed, maxSlugLength)
			}
			if err := validateMetadataValue(v, depth+1, nodes); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported type %T", value)
	}
}

func mapAPIKeyResponse(record storage.APIKeyRecord) apiKeyResponse {
	return apiKeyResponse{
		ID:        record.ID,
		Name:      record.Name,
		Hint:      record.KeyHint,
		CreatedAt: record.CreatedAt,
		RevokedAt: record.RevokedAt,
	}
}

func mapWebhookEndpointResponse(endpoint storage.WebhookEndpoint) webhookEndpointResponse {
	return webhookEndpointResponse{
		ID:        endpoint.ID,
		Name:      endpoint.Name,
		URL:       endpoint.URL,
		Events:    endpoint.Events,
		Enabled:   endpoint.Enabled,
		CreatedAt: endpoint.CreatedAt,
		UpdatedAt: endpoint.UpdatedAt,
	}
}

func parsePathID(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("id is required")
	}

	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("id must be a positive integer")
	}

	return id, nil
}

func parsePositiveIntQuery(values url.Values, name string, defaultValue, maxValue int) (int, error) {
	raw := strings.TrimSpace(values.Get(name))
	if raw == "" {
		return defaultValue, nil
	}

	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	if maxValue > 0 && value > maxValue {
		return maxValue, nil
	}

	return value, nil
}

func normalizeWebhookEvents(events []string) ([]string, error) {
	if len(events) == 0 {
		return nil, fmt.Errorf("events must contain at least one event")
	}

	seen := make(map[string]struct{}, len(events))
	normalized := make([]string, 0, len(events))
	for _, raw := range events {
		event := strings.TrimSpace(raw)
		if event == "" {
			return nil, fmt.Errorf("events must not contain empty values")
		}

		if _, ok := supportedWebhookEventSet[event]; !ok {
			return nil, fmt.Errorf("unsupported webhook event %q", event)
		}

		if _, ok := seen[event]; ok {
			continue
		}
		seen[event] = struct{}{}
		normalized = append(normalized, event)
	}

	sort.Slice(normalized, func(i, j int) bool {
		return supportedWebhookEventOrder[normalized[i]] < supportedWebhookEventOrder[normalized[j]]
	})

	return normalized, nil
}

func validateWebhookURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url is invalid")
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("url must use http or https")
	}

	if strings.TrimSpace(parsed.Host) == "" {
		return fmt.Errorf("url must include host")
	}

	return nil
}

func hashManagementAPIKeys(keys map[string]struct{}) [][]byte {
	hashes := make([][]byte, 0, len(keys))
	for key := range keys {
		hashed, err := bcrypt.GenerateFromPassword([]byte(key), bcrypt.DefaultCost+2)
		if err != nil {
			panic(fmt.Sprintf("hash management api key: %v", err))
		}
		hashes = append(hashes, hashed)
	}

	return hashes
}
