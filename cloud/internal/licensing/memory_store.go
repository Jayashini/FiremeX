package licensing

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore is a thread-safe in-memory implementation of Store that enforces
// the exact atomic installation limits and uniqueness invariants of PostgreSQL.
type MemoryStore struct {
	mu              sync.Mutex
	plans           map[PlanCode]PlanSpec
	customers       map[string]CustomerRecord
	customerByEmail map[string]string
	licenses        map[string]LicenseRecord
	licenseByHash   map[string]string
	installations   map[string]InstallationRecord // keyed by InstallationRecord.ID
	signingKeys     map[string]PublicKeyRecord
	auditEvents     []AuditEvent
	nextAuditID     int64
}

// NewMemoryStore creates an initialized MemoryStore seeded with DefaultPlans().
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		plans:           DefaultPlans(),
		customers:       make(map[string]CustomerRecord),
		customerByEmail: make(map[string]string),
		licenses:        make(map[string]LicenseRecord),
		licenseByHash:   make(map[string]string),
		installations:   make(map[string]InstallationRecord),
		signingKeys:     make(map[string]PublicKeyRecord),
		nextAuditID:     1,
	}
}

func (m *MemoryStore) GetPlan(_ context.Context, code PlanCode) (PlanSpec, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.plans[code]
	if !ok {
		return PlanSpec{}, ErrNotFound
	}
	return p, nil
}

func (m *MemoryStore) CreateCustomer(_ context.Context, c CustomerRecord) (CustomerRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	email := strings.ToLower(strings.TrimSpace(c.Email))
	if _, exists := m.customerByEmail[email]; exists {
		return CustomerRecord{}, ErrConflict
	}
	c.Email = email
	if c.Status == "" {
		c.Status = "active"
	}
	m.customers[c.ID] = c
	m.customerByEmail[email] = c.ID
	return c, nil
}

func (m *MemoryStore) GetCustomer(_ context.Context, id string) (CustomerRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.customers[id]
	if !ok {
		return CustomerRecord{}, ErrNotFound
	}
	return c, nil
}

func (m *MemoryStore) CreateLicense(_ context.Context, lic LicenseRecord) (LicenseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.customers[lic.CustomerID]; !ok {
		return LicenseRecord{}, ErrNotFound
	}
	if _, exists := m.licenseByHash[lic.KeyHash]; exists {
		return LicenseRecord{}, ErrConflict
	}
	m.licenses[lic.ID] = lic
	m.licenseByHash[lic.KeyHash] = lic.ID
	return lic, nil
}

func (m *MemoryStore) GetLicenseByID(_ context.Context, id string) (LicenseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lic, ok := m.licenses[id]
	if !ok {
		return LicenseRecord{}, ErrNotFound
	}
	return lic, nil
}

func (m *MemoryStore) ActivateInstallation(_ context.Context, params ActivateParams) (ActivateStoreResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	licID, ok := m.licenseByHash[params.KeyHash]
	if !ok {
		return ActivateStoreResult{}, ErrInvalidKey
	}
	lic := m.licenses[licID]

	if lic.Status == StatusRevoked {
		return ActivateStoreResult{License: lic}, ErrLicenseRevoked
	}
	if lic.Status == StatusExpired || params.Now.After(lic.GraceUntil) {
		return ActivateStoreResult{License: lic}, ErrLicenseExpired
	}

	activeCount := 0
	for id, inst := range m.installations {
		if inst.Status != "active" {
			continue
		}
		if inst.InstallationID == params.InstallationID {
			if inst.LicenseID != lic.ID {
				return ActivateStoreResult{License: lic}, ErrInstallationAlreadyBound
			}
			// Idempotent re-activation on the same license.
			if params.Label != "" {
				inst.Label = params.Label
			}
			if params.AppVersion != "" {
				inst.AppVersion = params.AppVersion
			}
			if params.InstallationPublicKey != "" {
				inst.InstallationPublicKey = params.InstallationPublicKey
			}
			inst.LastRefreshedAt = params.Now
			inst.LastEntitlementRevision = lic.EntitlementRevision
			m.installations[id] = inst

			count := m.countActiveSlotsLocked(lic.ID)
			return ActivateStoreResult{
				License:          lic,
				Installation:     inst,
				AlreadyActivated: true,
				ActiveSlotCount:  count,
			}, nil
		}
		if inst.LicenseID == lic.ID {
			activeCount++
		}
	}

	if activeCount >= lic.MaxInstallations {
		return ActivateStoreResult{License: lic, ActiveSlotCount: activeCount}, ErrInstallationLimitReached
	}

	inst := InstallationRecord{
		ID:                      params.InstallationRecordID,
		LicenseID:               lic.ID,
		InstallationID:          params.InstallationID,
		InstallationPublicKey:   params.InstallationPublicKey,
		Label:                   params.Label,
		AppVersion:              params.AppVersion,
		Status:                  "active",
		LastEntitlementRevision: lic.EntitlementRevision,
		ActivatedAt:             params.Now,
		LastRefreshedAt:         params.Now,
	}
	m.installations[inst.ID] = inst

	return ActivateStoreResult{
		License:          lic,
		Installation:     inst,
		AlreadyActivated: false,
		ActiveSlotCount:  activeCount + 1,
	}, nil
}

func (m *MemoryStore) RefreshInstallation(_ context.Context, licenseID, installationID, appVersion string, now time.Time) (RefreshStoreResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lic, ok := m.licenses[licenseID]
	if !ok {
		return RefreshStoreResult{}, ErrNotFound
	}

	// Look for active installation binding first; fall back to latest historical binding.
	var matchedID string
	var matched InstallationRecord
	found := false
	for id, inst := range m.installations {
		if inst.LicenseID != licenseID || inst.InstallationID != installationID {
			continue
		}
		if !found || inst.Status == "active" || inst.ActivatedAt.After(matched.ActivatedAt) {
			matchedID = id
			matched = inst
			found = true
			if inst.Status == "active" {
				break
			}
		}
	}
	if !found {
		return RefreshStoreResult{}, ErrInstallationNotActive
	}

	if matched.Status == "active" {
		if appVersion != "" {
			matched.AppVersion = appVersion
		}
		matched.LastRefreshedAt = now
		matched.LastEntitlementRevision = lic.EntitlementRevision
		m.installations[matchedID] = matched
	}

	return RefreshStoreResult{
		License:            lic,
		Installation:       matched,
		InstallationActive: matched.Status == "active",
	}, nil
}

func (m *MemoryStore) DeactivateInstallation(_ context.Context, licenseID, installationID, reason string, now time.Time) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for id, inst := range m.installations {
		if inst.LicenseID == licenseID && inst.InstallationID == installationID && inst.Status == "active" {
			t := now.UTC()
			inst.Status = "deactivated"
			inst.DeactivatedAt = &t
			inst.DeactivationReason = reason
			m.installations[id] = inst
			return t, nil
		}
	}
	return time.Time{}, ErrInstallationNotActive
}

func (m *MemoryStore) RevokeLicense(_ context.Context, licenseID, reason string, now time.Time) (LicenseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lic, ok := m.licenses[licenseID]
	if !ok {
		return LicenseRecord{}, ErrNotFound
	}
	t := now.UTC()
	lic.Status = StatusRevoked
	lic.RevokedAt = &t
	lic.RevokedReason = reason
	lic.EntitlementRevision++
	lic.UpdatedAt = t
	m.licenses[licenseID] = lic
	return lic, nil
}

func (m *MemoryStore) UpdateLicense(_ context.Context, licenseID string, update LicenseUpdate, now time.Time) (LicenseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lic, ok := m.licenses[licenseID]
	if !ok {
		return LicenseRecord{}, ErrNotFound
	}
	if update.PlanCode != nil {
		lic.PlanCode = *update.PlanCode
	}
	if update.Status != nil {
		lic.Status = *update.Status
		if *update.Status != StatusRevoked {
			lic.RevokedAt = nil
			lic.RevokedReason = ""
		}
	}
	if update.MaxCameras != nil {
		lic.MaxCameras = *update.MaxCameras
	}
	if update.MaxInstallations != nil {
		lic.MaxInstallations = *update.MaxInstallations
	}
	if update.OfflineGraceHours != nil {
		lic.OfflineGraceHours = *update.OfflineGraceHours
	}
	if update.RenewalGraceHours != nil {
		lic.RenewalGraceHours = *update.RenewalGraceHours
	}
	if update.ExpiresAt != nil {
		lic.ExpiresAt = update.ExpiresAt.UTC()
	}
	if update.GraceUntil != nil {
		lic.GraceUntil = update.GraceUntil.UTC()
	}
	lic.EntitlementRevision++
	lic.UpdatedAt = now.UTC()
	m.licenses[licenseID] = lic
	return lic, nil
}

func (m *MemoryStore) UpsertSigningKey(_ context.Context, rec PublicKeyRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.Status == "active" {
		for kid, existing := range m.signingKeys {
			if kid != rec.KID && existing.Status == "active" {
				existing.Status = "retired"
				m.signingKeys[kid] = existing
			}
		}
	}
	m.signingKeys[rec.KID] = rec
	return nil
}

func (m *MemoryStore) ListPublicKeys(_ context.Context) ([]PublicKeyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PublicKeyRecord, 0, len(m.signingKeys))
	for _, rec := range m.signingKeys {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) RecordAuditEvent(_ context.Context, ev AuditEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev.ID = m.nextAuditID
	m.nextAuditID++
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	m.auditEvents = append(m.auditEvents, ev)
	return nil
}

func (m *MemoryStore) ListAuditEvents(_ context.Context, licenseID string, limit int) ([]AuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := make([]AuditEvent, 0, limit)
	for i := len(m.auditEvents) - 1; i >= 0 && len(out) < limit; i-- {
		ev := m.auditEvents[i]
		if licenseID == "" || ev.LicenseID == licenseID {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (m *MemoryStore) countActiveSlotsLocked(licenseID string) int {
	n := 0
	for _, inst := range m.installations {
		if inst.LicenseID == licenseID && inst.Status == "active" {
			n++
		}
	}
	return n
}
