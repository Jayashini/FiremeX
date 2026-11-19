// Package licensing defines the cryptographic entitlement contract, activation
// key primitives, and Ed25519 signing/verification logic shared by the FiremeX
// cloud issuer and local verification pipeline.
package licensing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	// SchemaVersion is the current entitlement payload schema version.
	SchemaVersion = 1

	// ProductName identifies FiremeX entitlements across signing domains.
	ProductName = "firemex"

	// AudienceLocal restricts signed entitlements to local FiremeX deployments.
	AudienceLocal = "firemex-local"

	// AlgorithmEd25519 is the only signature algorithm accepted for entitlements.
	AlgorithmEd25519 = "Ed25519"

	// SignatureDomain separates entitlement signatures from any other Ed25519
	// message signed by the platform.
	SignatureDomain = "firemex-entitlement-v1\n"

	// MaxEnvelopeBytes caps accepted signed envelope size to protect parsers
	// against oversized payloads.
	MaxEnvelopeBytes = 16 * 1024

	// DefaultClockSkewTolerance allows ordinary NTP drift when validating NotBefore.
	DefaultClockSkewTolerance = 15 * time.Minute

	// DefaultRefreshInterval is the recommended background refresh cadence.
	DefaultRefreshInterval = 6 * time.Hour
)

// EntitlementStatus represents the cloud-authoritative status carried inside a
// signed entitlement payload.
type EntitlementStatus string

const (
	StatusActive       EntitlementStatus = "active"
	StatusRenewalGrace EntitlementStatus = "renewal_grace"
	StatusExpired      EntitlementStatus = "expired"
	StatusRevoked      EntitlementStatus = "revoked"
)

// LocalLicenseState represents the effective runtime license state evaluated on
// a local FiremeX installation.
type LocalLicenseState string

const (
	StateUnactivated  LocalLicenseState = "unactivated"
	StateActive       LocalLicenseState = "active"
	StateOfflineGrace LocalLicenseState = "offline_grace"
	StateRenewalGrace LocalLicenseState = "renewal_grace"
	StateExpired      LocalLicenseState = "expired"
	StateRevoked      LocalLicenseState = "revoked"
	StateInvalid      LocalLicenseState = "invalid"
)

// PlanCode identifies server-controlled commercial tiers.
type PlanCode string

const (
	PlanPilot      PlanCode = "pilot"
	PlanStarter    PlanCode = "starter"
	PlanFactory    PlanCode = "factory"
	PlanEnterprise PlanCode = "enterprise"
)

// PlanSpec defines default server-controlled entitlement bounds for a plan.
type PlanSpec struct {
	Code              PlanCode      `json:"code"`
	Name              string        `json:"name"`
	MaxCameras        int           `json:"max_cameras"`
	MaxInstallations  int           `json:"max_installations"`
	OfflineGrace      time.Duration `json:"offline_grace"`
	RenewalGrace      time.Duration `json:"renewal_grace"`
	PubliclyAvailable bool          `json:"publicly_available"`
}

// DefaultPlans returns the canonical server-side plan definitions matching
// cloud/migrations/0001_customers_and_licenses.sql.
func DefaultPlans() map[PlanCode]PlanSpec {
	return map[PlanCode]PlanSpec{
		PlanPilot: {
			Code:              PlanPilot,
			Name:              "Pilot / Trial",
			MaxCameras:        4,
			MaxInstallations:  1,
			OfflineGrace:      72 * time.Hour,
			RenewalGrace:      0,
			PubliclyAvailable: false,
		},
		PlanStarter: {
			Code:              PlanStarter,
			Name:              "Starter Site",
			MaxCameras:        8,
			MaxInstallations:  1,
			OfflineGrace:      168 * time.Hour,
			RenewalGrace:      72 * time.Hour,
			PubliclyAvailable: true,
		},
		PlanFactory: {
			Code:              PlanFactory,
			Name:              "Factory Operations",
			MaxCameras:        24,
			MaxInstallations:  1,
			OfflineGrace:      336 * time.Hour,
			RenewalGrace:      168 * time.Hour,
			PubliclyAvailable: true,
		},
		PlanEnterprise: {
			Code:              PlanEnterprise,
			Name:              "Enterprise Site",
			MaxCameras:        64,
			MaxInstallations:  3,
			OfflineGrace:      336 * time.Hour,
			RenewalGrace:      168 * time.Hour,
			PubliclyAvailable: true,
		},
	}
}

// Limits holds numeric resource quotas enforced locally by FiremeX APIs and
// the background detection worker.
type Limits struct {
	MaxCameras       int `json:"max_cameras"`
	MaxInstallations int `json:"max_installations"`
}

// EntitlementPayload is the canonical JSON document signed by the cloud issuer.
type EntitlementPayload struct {
	SchemaVersion     int               `json:"schema_version"`
	Product           string            `json:"product"`
	Audience          string            `json:"audience"`
	EntitlementID     string            `json:"entitlement_id"`
	Revision          int64             `json:"revision"`
	LicenseID         string            `json:"license_id"`
	CustomerID        string            `json:"customer_id"`
	InstallationID    string            `json:"installation_id"`
	PlanCode          PlanCode          `json:"plan_code"`
	Status            EntitlementStatus `json:"status"`
	Limits            Limits            `json:"limits"`
	IssuedAt          time.Time         `json:"issued_at"`
	NotBefore         time.Time         `json:"not_before"`
	ExpiresAt         time.Time         `json:"expires_at"`
	OfflineValidUntil time.Time         `json:"offline_valid_until"`
	GraceUntil        time.Time         `json:"grace_until"`
	RevokedAt         *time.Time        `json:"revoked_at,omitempty"`
	RevokedReason     string            `json:"revoked_reason,omitempty"`
}

// NormalizeUTC converts every timestamp in the payload to UTC truncated to seconds.
func (p *EntitlementPayload) NormalizeUTC() {
	p.IssuedAt = p.IssuedAt.UTC().Truncate(time.Second)
	p.NotBefore = p.NotBefore.UTC().Truncate(time.Second)
	p.ExpiresAt = p.ExpiresAt.UTC().Truncate(time.Second)
	p.OfflineValidUntil = p.OfflineValidUntil.UTC().Truncate(time.Second)
	p.GraceUntil = p.GraceUntil.UTC().Truncate(time.Second)
	if p.RevokedAt != nil {
		t := p.RevokedAt.UTC().Truncate(time.Second)
		p.RevokedAt = &t
	}
}

// Validate enforces structural, identity, quota, and time-window invariants.
func (p EntitlementPayload) Validate() error {
	if p.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported schema_version %d (want %d)", p.SchemaVersion, SchemaVersion)
	}
	if p.Product != ProductName {
		return fmt.Errorf("invalid product %q", p.Product)
	}
	if p.Audience != AudienceLocal {
		return fmt.Errorf("invalid audience %q", p.Audience)
	}
	if strings.TrimSpace(p.EntitlementID) == "" {
		return errors.New("entitlement_id is required")
	}
	if p.Revision < 1 {
		return errors.New("revision must be >= 1")
	}
	if strings.TrimSpace(p.LicenseID) == "" {
		return errors.New("license_id is required")
	}
	if strings.TrimSpace(p.CustomerID) == "" {
		return errors.New("customer_id is required")
	}
	if strings.TrimSpace(p.InstallationID) == "" {
		return errors.New("installation_id is required")
	}
	if strings.TrimSpace(string(p.PlanCode)) == "" {
		return errors.New("plan_code is required")
	}
	switch p.Status {
	case StatusActive, StatusRenewalGrace, StatusExpired, StatusRevoked:
	default:
		return fmt.Errorf("invalid status %q", p.Status)
	}
	if p.Limits.MaxCameras < 1 {
		return errors.New("limits.max_cameras must be >= 1")
	}
	if p.Limits.MaxInstallations < 1 {
		return errors.New("limits.max_installations must be >= 1")
	}
	if p.IssuedAt.IsZero() || p.NotBefore.IsZero() || p.ExpiresAt.IsZero() || p.OfflineValidUntil.IsZero() || p.GraceUntil.IsZero() {
		return errors.New("issued_at, not_before, expires_at, offline_valid_until, and grace_until are required")
	}
	if p.NotBefore.After(p.ExpiresAt) {
		return errors.New("not_before cannot be after expires_at")
	}
	if p.GraceUntil.Before(p.ExpiresAt) {
		return errors.New("grace_until cannot be before expires_at")
	}
	if p.Status == StatusActive && p.IssuedAt.After(p.ExpiresAt) {
		return errors.New("active entitlement issued_at cannot be after expires_at")
	}
	if p.Status == StatusRevoked && (p.RevokedAt == nil || p.RevokedAt.IsZero()) {
		return errors.New("revoked_at is required when status is revoked")
	}
	if p.Status != StatusRevoked && p.RevokedAt != nil {
		return errors.New("revoked_at must be omitted unless status is revoked")
	}
	return nil
}

// SignedEnvelope is the wire and on-disk transport container for a signed
// entitlement. Verifiers check Sig over SignatureDomain || decoded Payload
// before trusting any field inside the JSON payload.
type SignedEnvelope struct {
	Alg     string `json:"alg"`
	KID     string `json:"kid"`
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

// MarshalEnvelope serializes the envelope to JSON and enforces MaxEnvelopeBytes.
func MarshalEnvelope(env SignedEnvelope) ([]byte, error) {
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("marshal envelope: %w", err)
	}
	if len(raw) > MaxEnvelopeBytes {
		return nil, fmt.Errorf("envelope size %d exceeds maximum %d bytes", len(raw), MaxEnvelopeBytes)
	}
	return raw, nil
}

// UnmarshalEnvelope strictly decodes a SignedEnvelope from UTF-8 JSON.
func UnmarshalEnvelope(raw []byte) (SignedEnvelope, error) {
	var env SignedEnvelope
	if len(raw) == 0 {
		return env, errors.New("empty envelope")
	}
	if len(raw) > MaxEnvelopeBytes {
		return env, fmt.Errorf("envelope size %d exceeds maximum %d bytes", len(raw), MaxEnvelopeBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return env, fmt.Errorf("decode envelope: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return env, errors.New("unexpected trailing data after envelope JSON")
	}
	return env, nil
}

// ---------------------------------------------------------------------------
// Cloud Activation / Refresh / Deactivation API DTOs (docs/license-lifecycle.md §8)
// ---------------------------------------------------------------------------

// ActivateRequest exchanges an activation key for a signed installation entitlement.
type ActivateRequest struct {
	ActivationKey         string `json:"activation_key"`
	InstallationID        string `json:"installation_id"`
	InstallationLabel     string `json:"installation_label,omitempty"`
	InstallationPublicKey string `json:"installation_public_key,omitempty"`
	AppVersion            string `json:"app_version,omitempty"`
}

// ActivateResponse returns the freshly signed entitlement envelope and refresh hint.
type ActivateResponse struct {
	Envelope            SignedEnvelope `json:"envelope"`
	RefreshAfterSeconds int64          `json:"refresh_after_seconds"`
}

// RefreshRequest requests a newly signed entitlement for an already bound installation.
type RefreshRequest struct {
	InstallationID  string `json:"installation_id"`
	LicenseID       string `json:"license_id"`
	CurrentRevision int64  `json:"current_revision"`
	AppVersion      string `json:"app_version,omitempty"`
}

// RefreshResponse returns an updated signed entitlement envelope.
type RefreshResponse struct {
	Envelope            SignedEnvelope `json:"envelope"`
	RefreshAfterSeconds int64          `json:"refresh_after_seconds"`
}

// DeactivateRequest releases an active installation slot so the license can transfer.
type DeactivateRequest struct {
	InstallationID string `json:"installation_id"`
	LicenseID      string `json:"license_id"`
	Reason         string `json:"reason,omitempty"`
}

// DeactivateResponse confirms installation deactivation.
type DeactivateResponse struct {
	Deactivated   bool      `json:"deactivated"`
	DeactivatedAt time.Time `json:"deactivated_at"`
}

// PublicKeyRecord publishes a non-secret Ed25519 verification key for rotation.
type PublicKeyRecord struct {
	KID       string    `json:"kid"`
	Alg       string    `json:"alg"`
	PublicKey string    `json:"public_key"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// PublicKeySetResponse is returned by GET /v1/keys/public.
type PublicKeySetResponse struct {
	Keys []PublicKeyRecord `json:"keys"`
}
