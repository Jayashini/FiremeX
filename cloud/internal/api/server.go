// Package api exposes the versioned HTTP interface for the FiremeX Cloud
// licensing service.
package api

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/firemex/cloud/internal/licensing"
)

const maxRequestBodyBytes = 32 * 1024

// EntitlementHeader carries a base64url-encoded SignedEnvelope authenticating
// refresh and deactivation requests from a bound local installation.
const EntitlementHeader = "X-FiremeX-Entitlement"

// ServerOptions configures HTTP behavior for Server.
type ServerOptions struct {
	AdminToken        string
	ActivatePerMin    int
	RefreshPerMin     int
	TrustProxyHeaders bool
	CORSOrigins       []string
	NowFn             func() time.Time
}

// Server serves the Cloud Licensing REST API.
type Server struct {
	issuer            *licensing.Issuer
	adminToken        string
	activateLimiter   *RateLimiter
	refreshLimiter    *RateLimiter
	trustProxyHeaders bool
	corsOrigins       map[string]bool
	nowFn             func() time.Time
}

// NewServer constructs an HTTP licensing Server.
func NewServer(issuer *licensing.Issuer, opts ServerOptions) *Server {
	activateLimit := opts.ActivatePerMin
	if activateLimit <= 0 {
		activateLimit = 10
	}
	refreshLimit := opts.RefreshPerMin
	if refreshLimit <= 0 {
		refreshLimit = 60
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	origins := make(map[string]bool, len(opts.CORSOrigins))
	for _, o := range opts.CORSOrigins {
		if o = strings.TrimSpace(o); o != "" {
			origins[o] = true
		}
	}

	return &Server{
		issuer:            issuer,
		adminToken:        strings.TrimSpace(opts.AdminToken),
		activateLimiter:   NewRateLimiter(activateLimit, time.Minute),
		refreshLimiter:    NewRateLimiter(refreshLimit, time.Minute),
		trustProxyHeaders: opts.TrustProxyHeaders,
		corsOrigins:       origins,
		nowFn:             nowFn,
	}
}

// Handler returns the configured root http.Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /v1/keys/public", s.handlePublicKeys)

	mux.HandleFunc("POST /v1/licenses/activate", s.withRateLimit(s.activateLimiter, s.handleActivate))
	mux.HandleFunc("POST /v1/licenses/refresh", s.withRateLimit(s.refreshLimiter, s.handleRefresh))
	mux.HandleFunc("POST /v1/licenses/deactivate", s.withRateLimit(s.refreshLimiter, s.handleDeactivate))

	mux.HandleFunc("POST /v1/admin/customers", s.withAdminAuth(s.handleAdminCreateCustomer))
	mux.HandleFunc("POST /v1/admin/licenses", s.withAdminAuth(s.handleAdminIssueLicense))
	mux.HandleFunc("POST /v1/admin/licenses/{id}/revoke", s.withAdminAuth(s.handleAdminRevokeLicense))
	mux.HandleFunc("GET /v1/admin/licenses/{id}/audit", s.withAdminAuth(s.handleAdminAuditEvents))

	return s.withSecurityAndLogging(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"service": "firemex-cloud",
		"time":    s.nowFn().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handlePublicKeys(w http.ResponseWriter, r *http.Request) {
	res, err := s.issuer.PublicKeys(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load public keys")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleActivate(w http.ResponseWriter, r *http.Request) {
	var req licensing.ActivateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	res, err := s.issuer.Activate(r.Context(), req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	env, err := extractEntitlementCredential(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}

	var req licensing.RefreshRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	res, err := s.issuer.Refresh(r.Context(), env, req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeactivate(w http.ResponseWriter, r *http.Request) {
	env, err := extractEntitlementCredential(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}

	var req licensing.DeactivateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	res, err := s.issuer.Deactivate(r.Context(), env, req, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAdminCreateCustomer(w http.ResponseWriter, r *http.Request) {
	var in licensing.CreateCustomerInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	rec, err := s.issuer.CreateCustomer(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleAdminIssueLicense(w http.ResponseWriter, r *http.Request) {
	var in licensing.IssueLicenseInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	in.ActorID = "cloud_admin"
	in.RemoteIP = s.clientIP(r)

	issued, err := s.issuer.IssueLicense(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, issued)
}

func (s *Server) handleAdminRevokeLicense(w http.ResponseWriter, r *http.Request) {
	licenseID := strings.TrimSpace(r.PathValue("id"))
	if licenseID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "license id is required")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	}
	lic, err := s.issuer.RevokeLicense(r.Context(), licenseID, body.Reason, "cloud_admin", s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, lic)
}

func (s *Server) handleAdminAuditEvents(w http.ResponseWriter, r *http.Request) {
	licenseID := strings.TrimSpace(r.PathValue("id"))
	limit := 50
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 && parsed <= 200 {
			limit = parsed
		}
	}
	events, err := s.issuer.AuditEvents(r.Context(), licenseID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load audit events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) withRateLimit(limiter *RateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := s.clientIP(r)
		allowed, retryAfter := limiter.Allow(ip, s.nowFn())
		if !allowed {
			secs := int(math.Ceil(retryAfter.Seconds()))
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests; retry later")
			return
		}
		next(w, r)
	}
}

func (s *Server) withAdminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.adminToken == "" {
			writeError(w, http.StatusServiceUnavailable, "admin_disabled", "CLOUD_ADMIN_TOKEN is not configured")
			return
		}
		auth := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(auth, "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(s.adminToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid admin credentials")
			return
		}
		next(w, r)
	}
}

func (s *Server) withSecurityAndLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")

		if origin := r.Header.Get("Origin"); origin != "" && s.corsOrigins[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, "+EntitlementHeader)
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		// Log method, path, status, and duration ONLY — never headers, tokens, or request bodies.
		log.Printf("cloud-api %s %s status=%d duration=%s ip=%s",
			r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond), s.clientIP(r))
	})
}

func (s *Server) clientIP(r *http.Request) string {
	if s.trustProxyHeaders {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			if first, _, _ := strings.Cut(xff, ","); strings.TrimSpace(first) != "" {
				return strings.TrimSpace(first)
			}
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func extractEntitlementCredential(r *http.Request) (licensing.SignedEnvelope, error) {
	encoded := strings.TrimSpace(r.Header.Get(EntitlementHeader))
	if encoded == "" {
		if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(auth, "Entitlement ") {
			encoded = strings.TrimSpace(strings.TrimPrefix(auth, "Entitlement "))
		}
	}
	if encoded == "" {
		return licensing.SignedEnvelope{}, errors.New("missing entitlement credential header")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return licensing.SignedEnvelope{}, errors.New("malformed entitlement credential encoding")
	}
	env, err := licensing.UnmarshalEnvelope(raw)
	if err != nil {
		return licensing.SignedEnvelope{}, errors.New("malformed entitlement envelope")
	}
	return env, nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid JSON request body")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, licensing.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, licensing.ErrInvalidKey):
		writeError(w, http.StatusUnauthorized, "invalid_key", "activation key is invalid")
	case errors.Is(err, licensing.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid installation entitlement credential")
	case errors.Is(err, licensing.ErrLicenseRevoked):
		writeError(w, http.StatusForbidden, "license_revoked", "this license has been revoked")
	case errors.Is(err, licensing.ErrLicenseExpired):
		writeError(w, http.StatusForbidden, "license_expired", "this license has expired")
	case errors.Is(err, licensing.ErrInstallationLimitReached):
		writeError(w, http.StatusConflict, "installation_limit_reached", "maximum active installations reached for this license")
	case errors.Is(err, licensing.ErrInstallationAlreadyBound):
		writeError(w, http.StatusConflict, "installation_already_bound", "this installation is already bound to another active license")
	case errors.Is(err, licensing.ErrInstallationNotActive):
		writeError(w, http.StatusConflict, "installation_not_active", "installation is not currently active for this license")
	case errors.Is(err, licensing.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "resource already exists")
	case errors.Is(err, licensing.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "requested resource was not found")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "unexpected server error")
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": message,
		"code":  code,
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
