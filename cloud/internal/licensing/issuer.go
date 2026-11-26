package licensing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Issuer coordinates commercial license issuance, revocation, and signed
// entitlement generation backed by a Store and an Ed25519 Signer.
type Issuer struct {
	store           Store
	signer          *Signer
	ring            *KeyRing
	refreshInterval time.Duration
	nowFn           func() time.Time
}

// IssuerOption customizes an Issuer instance (primarily for deterministic testing).
type IssuerOption func(*Issuer)

// WithClock overrides the UTC clock used by Issuer.
func WithClock(fn func() time.Time) IssuerOption {
	return func(i *Issuer) {
		if fn != nil {
			i.nowFn = fn
		}
	}
}

// WithRefreshInterval sets the refresh hint returned to local installations.
func WithRefreshInterval(d time.Duration) IssuerOption {
	return func(i *Issuer) {
		if d > 0 {
			i.refreshInterval = d
		}
	}
}

// NewIssuer constructs an Issuer and registers the active signing public key in Store.
func NewIssuer(ctx context.Context, store Store, signer *Signer, ring *KeyRing, opts ...IssuerOption) (*Issuer, error) {
	if store == nil {
		return nil, errors.New("store is required")
	}
	if signer == nil {
		return nil, errors.New("signer is required")
	}
	if ring == nil {
		return nil, errors.New("verification key ring is required")
	}

	iss := &Issuer{
		store:           store,
		signer:          signer,
		ring:            ring,
		refreshInterval: DefaultRefreshInterval,
		nowFn:           func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		opt(iss)
	}

	pubEncoded, err := EncodePublicKey(signer.PublicKey())
	if err != nil {
		return nil, err
	}
	if err := store.UpsertSigningKey(ctx, PublicKeyRecord{
		KID:       signer.KID(),
		Alg:       AlgorithmEd25519,
		PublicKey: pubEncoded,
		Status:    "active",
		CreatedAt: iss.now(),
	}); err != nil {
		return nil, fmt.Errorf("register active signing public key: %w", err)
	}

	return iss, nil
}

// CreateCustomerInput describes a new cloud customer organization.
type CreateCustomerInput struct {
	Email       string `json:"email"`
	CompanyName string `json:"company_name"`
	CountryCode string `json:"country_code,omitempty"`
}

// CreateCustomer validates and creates a cloud customer account.
func (i *Issuer) CreateCustomer(ctx context.Context, in CreateCustomerInput) (CustomerRecord, error) {
	email := strings.ToLower(strings.TrimSpace(in.Email))
	company := strings.TrimSpace(in.CompanyName)
	if email == "" || !strings.Contains(email, "@") || company == "" {
		return CustomerRecord{}, fmt.Errorf("%w: valid email and company_name are required", ErrInvalidInput)
	}
	now := i.now()
	rec := CustomerRecord{
		ID:          newID("cus"),
		Email:       email,
		CompanyName: company,
		CountryCode: strings.ToUpper(strings.TrimSpace(in.CountryCode)),
		Status:      "active",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return i.store.CreateCustomer(ctx, rec)
}

// IssueLicenseInput requests issuance of a new commercial license key for a customer.
type IssueLicenseInput struct {
	CustomerID       string   `json:"customer_id"`
	SubscriptionID   string   `json:"subscription_id,omitempty"`
	PlanCode         PlanCode `json:"plan_code"`
	DurationDays     int      `json:"duration_days,omitempty"`
	MaxCameras       int      `json:"max_cameras,omitempty"`
	MaxInstallations int      `json:"max_installations,omitempty"`
	ActorID          string   `json:"-"`
	RemoteIP         string   `json:"-"`
}

// IssuedLicense returns the newly created license record alongside the one-time
// plaintext activation key. Callers must show/deliver ActivationKey securely
// and never log it.
type IssuedLicense struct {
	License       LicenseRecord `json:"license"`
	ActivationKey string        `json:"activation_key"`
}

// IssueLicense creates a server-controlled license backed by a high-entropy
// CSPRNG activation key (persisted only as a domain-separated SHA-256 hash).
func (i *Issuer) IssueLicense(ctx context.Context, in IssueLicenseInput) (IssuedLicense, error) {
	if strings.TrimSpace(in.CustomerID) == "" {
		return IssuedLicense{}, fmt.Errorf("%w: customer_id is required", ErrInvalidInput)
	}
	if _, err := i.store.GetCustomer(ctx, in.CustomerID); err != nil {
		return IssuedLicense{}, err
	}

	plan, err := i.store.GetPlan(ctx, in.PlanCode)
	if err != nil {
		return IssuedLicense{}, fmt.Errorf("%w: unknown plan_code %q", ErrInvalidInput, in.PlanCode)
	}

	durationDays := in.DurationDays
	if durationDays <= 0 {
		if plan.Code == PlanPilot {
			durationDays = 14
		} else {
			durationDays = 30
		}
	}
	if durationDays > 3650 {
		return IssuedLicense{}, fmt.Errorf("%w: duration_days cannot exceed 3650", ErrInvalidInput)
	}

	maxCameras := plan.MaxCameras
	if in.MaxCameras > 0 {
		maxCameras = in.MaxCameras
	}
	maxInstallations := plan.MaxInstallations
	if in.MaxInstallations > 0 {
		maxInstallations = in.MaxInstallations
	}

	rawKey, err := GenerateActivationKey()
	if err != nil {
		return IssuedLicense{}, err
	}
	keyHash, keyPrefix, err := HashActivationKey(rawKey)
	if err != nil {
		return IssuedLicense{}, err
	}

	now := i.now()
	expiresAt := now.Add(time.Duration(durationDays) * 24 * time.Hour)
	graceUntil := expiresAt.Add(plan.RenewalGrace)

	rec := LicenseRecord{
		ID:                  newID("lic"),
		CustomerID:          in.CustomerID,
		SubscriptionID:      strings.TrimSpace(in.SubscriptionID),
		PlanCode:            plan.Code,
		KeyPrefix:           keyPrefix,
		KeyHash:             keyHash,
		Status:              StatusActive,
		MaxCameras:          maxCameras,
		MaxInstallations:    maxInstallations,
		OfflineGraceHours:   int(plan.OfflineGrace / time.Hour),
		RenewalGraceHours:   int(plan.RenewalGrace / time.Hour),
		EntitlementRevision: 1,
		IssuedAt:            now,
		ExpiresAt:           expiresAt,
		GraceUntil:          graceUntil,
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	created, err := i.store.CreateLicense(ctx, rec)
	if err != nil {
		return IssuedLicense{}, err
	}

	_ = i.store.RecordAuditEvent(ctx, AuditEvent{
		EventType:  "license_issued",
		ActorType:  "admin",
		ActorID:    in.ActorID,
		CustomerID: created.CustomerID,
		LicenseID:  created.ID,
		KeyPrefix:  created.KeyPrefix,
		RemoteIP:   in.RemoteIP,
		Outcome:    "success",
		Metadata: map[string]any{
			"plan_code":         created.PlanCode,
			"max_cameras":       created.MaxCameras,
			"max_installations": created.MaxInstallations,
			"expires_at":        created.ExpiresAt.Format(time.RFC3339),
		},
		CreatedAt: now,
	})

	return IssuedLicense{
		License:       created,
		ActivationKey: rawKey,
	}, nil
}

// RevokeLicense marks a license revoked, increments its entitlement revision,
// and records an audit event so bound sites stop monitoring on next refresh.
func (i *Issuer) RevokeLicense(ctx context.Context, licenseID, reason, actorID, remoteIP string) (LicenseRecord, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "revoked_by_administrator"
	}
	now := i.now()
	lic, err := i.store.RevokeLicense(ctx, licenseID, reason, now)
	if err != nil {
		return LicenseRecord{}, err
	}
	_ = i.store.RecordAuditEvent(ctx, AuditEvent{
		EventType:  "license_revoked",
		ActorType:  "admin",
		ActorID:    actorID,
		CustomerID: lic.CustomerID,
		LicenseID:  lic.ID,
		KeyPrefix:  lic.KeyPrefix,
		RemoteIP:   remoteIP,
		Outcome:    "success",
		Reason:     reason,
		Metadata:   map[string]any{"revision": lic.EntitlementRevision},
		CreatedAt:  now,
	})
	return lic, nil
}

// PublicKeys returns the published Ed25519 verification keys for key rotation.
func (i *Issuer) PublicKeys(ctx context.Context) (PublicKeySetResponse, error) {
	keys, err := i.store.ListPublicKeys(ctx)
	if err != nil {
		return PublicKeySetResponse{}, err
	}
	return PublicKeySetResponse{Keys: keys}, nil
}

// AuditEvents returns recent redacted audit events for a license.
func (i *Issuer) AuditEvents(ctx context.Context, licenseID string, limit int) ([]AuditEvent, error) {
	return i.store.ListAuditEvents(ctx, licenseID, limit)
}

// SignEntitlement builds and signs a canonical EntitlementPayload for a bound
// installation at time now.
func (i *Issuer) SignEntitlement(lic LicenseRecord, installationID string, now time.Time, forceRevoked bool, revokeReason string) (SignedEnvelope, error) {
	now = now.UTC().Truncate(time.Second)

	status := lic.Status
	var revokedAt *time.Time
	reason := lic.RevokedReason
	revision := lic.EntitlementRevision
	if revision < 1 {
		revision = 1
	}

	offlineWindow := time.Duration(lic.OfflineGraceHours) * time.Hour
	offlineValidUntil := now.Add(offlineWindow)
	if offlineValidUntil.After(lic.GraceUntil) {
		offlineValidUntil = lic.GraceUntil
	}

	switch {
	case forceRevoked || status == StatusRevoked:
		status = StatusRevoked
		if lic.RevokedAt != nil && !lic.RevokedAt.IsZero() {
			t := lic.RevokedAt.UTC().Truncate(time.Second)
			revokedAt = &t
		} else {
			t := now
			revokedAt = &t
		}
		if revokeReason != "" {
			reason = revokeReason
		}
		if reason == "" {
			reason = "revoked"
		}
		offlineValidUntil = now
	case status == StatusExpired || now.After(lic.GraceUntil):
		status = StatusExpired
		offlineValidUntil = lic.GraceUntil
	case status == StatusRenewalGrace || now.After(lic.ExpiresAt):
		status = StatusRenewalGrace
	default:
		status = StatusActive
	}

	notBefore := lic.IssuedAt.UTC().Truncate(time.Second)
	if notBefore.After(lic.ExpiresAt) {
		notBefore = lic.ExpiresAt.UTC().Truncate(time.Second)
	}

	payload := EntitlementPayload{
		SchemaVersion:     SchemaVersion,
		Product:           ProductName,
		Audience:          AudienceLocal,
		EntitlementID:     newID("ent"),
		Revision:          revision,
		LicenseID:         lic.ID,
		CustomerID:        lic.CustomerID,
		InstallationID:    installationID,
		PlanCode:          lic.PlanCode,
		Status:            status,
		Limits:            Limits{MaxCameras: lic.MaxCameras, MaxInstallations: lic.MaxInstallations},
		IssuedAt:          now,
		NotBefore:         notBefore,
		ExpiresAt:         lic.ExpiresAt,
		OfflineValidUntil: offlineValidUntil,
		GraceUntil:        lic.GraceUntil,
		RevokedAt:         revokedAt,
		RevokedReason:     reason,
	}

	return i.signer.Sign(payload)
}

func (i *Issuer) now() time.Time {
	return i.nowFn().UTC().Truncate(time.Second)
}

func newID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}
