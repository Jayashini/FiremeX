package licensing

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors returned by Store and Issuer operations.
var (
	ErrNotFound                 = errors.New("not found")
	ErrConflict                 = errors.New("conflict")
	ErrInvalidInput             = errors.New("invalid input")
	ErrInvalidKey               = errors.New("invalid activation key")
	ErrLicenseExpired           = errors.New("license expired")
	ErrLicenseRevoked           = errors.New("license revoked")
	ErrInstallationLimitReached = errors.New("installation limit reached")
	ErrInstallationAlreadyBound = errors.New("installation already bound to another active license")
	ErrInstallationNotActive    = errors.New("installation is not active for this license")
	ErrUnauthorized             = errors.New("unauthorized")
)

// CustomerRecord represents a cloud customer organization (distinct from local operators).
type CustomerRecord struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	CompanyName string    `json:"company_name"`
	CountryCode string    `json:"country_code,omitempty"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// LicenseRecord represents a persisted commercial license.
// Plaintext activation keys are NEVER stored in this record.
type LicenseRecord struct {
	ID                  string            `json:"id"`
	CustomerID          string            `json:"customer_id"`
	SubscriptionID      string            `json:"subscription_id,omitempty"`
	PlanCode            PlanCode          `json:"plan_code"`
	KeyPrefix           string            `json:"key_prefix"`
	KeyHash             string            `json:"-"`
	Status              EntitlementStatus `json:"status"`
	MaxCameras          int               `json:"max_cameras"`
	MaxInstallations    int               `json:"max_installations"`
	OfflineGraceHours   int               `json:"offline_grace_hours"`
	RenewalGraceHours   int               `json:"renewal_grace_hours"`
	EntitlementRevision int64             `json:"entitlement_revision"`
	IssuedAt            time.Time         `json:"issued_at"`
	ExpiresAt           time.Time         `json:"expires_at"`
	GraceUntil          time.Time         `json:"grace_until"`
	RevokedAt           *time.Time        `json:"revoked_at,omitempty"`
	RevokedReason       string            `json:"revoked_reason,omitempty"`
	CreatedAt           time.Time         `json:"created_at"`
	UpdatedAt           time.Time         `json:"updated_at"`
}

// InstallationRecord represents a local FiremeX site bound to a license.
type InstallationRecord struct {
	ID                      string     `json:"id"`
	LicenseID               string     `json:"license_id"`
	InstallationID          string     `json:"installation_id"`
	InstallationPublicKey   string     `json:"installation_public_key,omitempty"`
	Label                   string     `json:"label,omitempty"`
	AppVersion              string     `json:"app_version,omitempty"`
	Status                  string     `json:"status"`
	LastEntitlementRevision int64      `json:"last_entitlement_revision"`
	ActivatedAt             time.Time  `json:"activated_at"`
	LastRefreshedAt         time.Time  `json:"last_refreshed_at"`
	DeactivatedAt           *time.Time `json:"deactivated_at,omitempty"`
	DeactivationReason      string     `json:"deactivation_reason,omitempty"`
}

// AuditEvent captures an append-only security/lifecycle audit trail entry.
// Activation keys MUST be redacted to KeyPrefix only.
type AuditEvent struct {
	ID             int64          `json:"id"`
	EventType      string         `json:"event_type"`
	ActorType      string         `json:"actor_type"`
	ActorID        string         `json:"actor_id,omitempty"`
	CustomerID     string         `json:"customer_id,omitempty"`
	LicenseID      string         `json:"license_id,omitempty"`
	InstallationID string         `json:"installation_id,omitempty"`
	KeyPrefix      string         `json:"key_prefix,omitempty"`
	RemoteIP       string         `json:"remote_ip,omitempty"`
	Outcome        string         `json:"outcome"`
	Reason         string         `json:"reason,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
}

// ActivateParams carries normalized inputs for an atomic installation activation.
type ActivateParams struct {
	KeyHash               string
	InstallationRecordID  string
	InstallationID        string
	InstallationPublicKey string
	Label                 string
	AppVersion            string
	Now                   time.Time
}

// ActivateStoreResult is returned after an atomic activation transaction commits.
type ActivateStoreResult struct {
	License           LicenseRecord
	Installation      InstallationRecord
	AlreadyActivated  bool
	ActiveSlotCount   int
}

// RefreshStoreResult is returned when a bound installation refreshes its entitlement.
type RefreshStoreResult struct {
	License            LicenseRecord
	Installation       InstallationRecord
	InstallationActive bool
}

// LicenseUpdate modifies a license's plan, limits, status, or validity period
// while atomically bumping entitlement_revision.
type LicenseUpdate struct {
	PlanCode          *PlanCode
	Status            *EntitlementStatus
	MaxCameras        *int
	MaxInstallations  *int
	OfflineGraceHours *int
	RenewalGraceHours *int
	ExpiresAt         *time.Time
	GraceUntil        *time.Time
}

// Store abstracts cloud licensing persistence (PostgreSQL in production,
// MemoryStore in zero-dependency local dev and deterministic tests).
type Store interface {
	GetPlan(ctx context.Context, code PlanCode) (PlanSpec, error)
	CreateCustomer(ctx context.Context, c CustomerRecord) (CustomerRecord, error)
	GetCustomer(ctx context.Context, id string) (CustomerRecord, error)
	CreateLicense(ctx context.Context, lic LicenseRecord) (LicenseRecord, error)
	GetLicenseByID(ctx context.Context, id string) (LicenseRecord, error)
	ActivateInstallation(ctx context.Context, params ActivateParams) (ActivateStoreResult, error)
	RefreshInstallation(ctx context.Context, licenseID, installationID, appVersion string, now time.Time) (RefreshStoreResult, error)
	DeactivateInstallation(ctx context.Context, licenseID, installationID, reason string, now time.Time) (time.Time, error)
	RevokeLicense(ctx context.Context, licenseID, reason string, now time.Time) (LicenseRecord, error)
	UpdateLicense(ctx context.Context, licenseID string, update LicenseUpdate, now time.Time) (LicenseRecord, error)
	UpsertSigningKey(ctx context.Context, rec PublicKeyRecord) error
	ListPublicKeys(ctx context.Context) ([]PublicKeyRecord, error)
	RecordAuditEvent(ctx context.Context, ev AuditEvent) error
	ListAuditEvents(ctx context.Context, licenseID string, limit int) ([]AuditEvent, error)
}
