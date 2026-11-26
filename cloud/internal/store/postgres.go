// Package store provides the PostgreSQL persistence backend for the FiremeX
// Cloud licensing service using pgxpool with transactional row locking.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/firemex/cloud/internal/licensing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore implements licensing.Store against PostgreSQL.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore connects to PostgreSQL, verifies connectivity, and returns a PostgresStore.
func NewPostgresStore(ctx context.Context, dsn string) (*PostgresStore, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database dsn: %w", err)
	}
	cfg.MaxConns = 15
	cfg.MinConns = 2

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return &PostgresStore{pool: pool}, nil
}

// Close releases all pooled database connections.
func (s *PostgresStore) Close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

func (s *PostgresStore) GetPlan(ctx context.Context, code licensing.PlanCode) (licensing.PlanSpec, error) {
	var p licensing.PlanSpec
	var offlineHours, renewalHours int
	err := s.pool.QueryRow(ctx, `
		SELECT code, name, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours, is_public
		FROM plans
		WHERE code = $1 AND is_active = TRUE
	`, string(code)).Scan(
		&p.Code, &p.Name, &p.MaxCameras, &p.MaxInstallations, &offlineHours, &renewalHours, &p.PubliclyAvailable,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.PlanSpec{}, licensing.ErrNotFound
	}
	if err != nil {
		return licensing.PlanSpec{}, err
	}
	p.OfflineGrace = time.Duration(offlineHours) * time.Hour
	p.RenewalGrace = time.Duration(renewalHours) * time.Hour
	return p, nil
}

func (s *PostgresStore) CreateCustomer(ctx context.Context, c licensing.CustomerRecord) (licensing.CustomerRecord, error) {
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	if c.Status == "" {
		c.Status = "active"
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO customers (id, email, company_name, country_code, status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, email, company_name, country_code, status, created_at, updated_at
	`, c.ID, c.Email, c.CompanyName, c.CountryCode, c.Status, c.CreatedAt, c.UpdatedAt).Scan(
		&c.ID, &c.Email, &c.CompanyName, &c.CountryCode, &c.Status, &c.CreatedAt, &c.UpdatedAt,
	)
	if isUniqueViolation(err) {
		return licensing.CustomerRecord{}, licensing.ErrConflict
	}
	return c, err
}

func (s *PostgresStore) GetCustomer(ctx context.Context, id string) (licensing.CustomerRecord, error) {
	var c licensing.CustomerRecord
	err := s.pool.QueryRow(ctx, `
		SELECT id, email, company_name, country_code, status, created_at, updated_at
		FROM customers
		WHERE id = $1 AND status <> 'deleted'
	`, id).Scan(&c.ID, &c.Email, &c.CompanyName, &c.CountryCode, &c.Status, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.CustomerRecord{}, licensing.ErrNotFound
	}
	return c, err
}

func (s *PostgresStore) CreateLicense(ctx context.Context, lic licensing.LicenseRecord) (licensing.LicenseRecord, error) {
	var subID any
	if lic.SubscriptionID != "" {
		subID = lic.SubscriptionID
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO licenses (
			id, customer_id, subscription_id, plan_code, key_prefix, key_hash,
			status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
			entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
			created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11,
			$12, $13, $14, $15, $16, $17,
			$18, $19
		)
		RETURNING id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		          status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		          entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		          created_at, updated_at
	`,
		lic.ID, lic.CustomerID, subID, string(lic.PlanCode), lic.KeyPrefix, lic.KeyHash,
		string(lic.Status), lic.MaxCameras, lic.MaxInstallations, lic.OfflineGraceHours, lic.RenewalGraceHours,
		lic.EntitlementRevision, lic.IssuedAt, lic.ExpiresAt, lic.GraceUntil, lic.RevokedAt, lic.RevokedReason,
		lic.CreatedAt, lic.UpdatedAt,
	).Scan(
		&lic.ID, &lic.CustomerID, &lic.SubscriptionID, &lic.PlanCode, &lic.KeyPrefix, &lic.KeyHash,
		&lic.Status, &lic.MaxCameras, &lic.MaxInstallations, &lic.OfflineGraceHours, &lic.RenewalGraceHours,
		&lic.EntitlementRevision, &lic.IssuedAt, &lic.ExpiresAt, &lic.GraceUntil, &lic.RevokedAt, &lic.RevokedReason,
		&lic.CreatedAt, &lic.UpdatedAt,
	)
	if isUniqueViolation(err) {
		return licensing.LicenseRecord{}, licensing.ErrConflict
	}
	return lic, err
}

func (s *PostgresStore) GetLicenseByID(ctx context.Context, id string) (licensing.LicenseRecord, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		       status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		       entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		       created_at, updated_at
		FROM licenses
		WHERE id = $1
	`, id)
	lic, err := scanLicense(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.LicenseRecord{}, licensing.ErrNotFound
	}
	return lic, err
}

// ActivateInstallation locks the target license row with FOR UPDATE so
// concurrent activations across multiple cloud replicas cannot exceed max_installations.
func (s *PostgresStore) ActivateInstallation(ctx context.Context, params licensing.ActivateParams) (licensing.ActivateStoreResult, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return licensing.ActivateStoreResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lic, err := scanLicense(tx.QueryRow(ctx, `
		SELECT id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		       status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		       entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		       created_at, updated_at
		FROM licenses
		WHERE key_hash = $1
		FOR UPDATE
	`, params.KeyHash))
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.ActivateStoreResult{}, licensing.ErrInvalidKey
	}
	if err != nil {
		return licensing.ActivateStoreResult{}, err
	}

	if lic.Status == licensing.StatusRevoked {
		return licensing.ActivateStoreResult{License: lic}, licensing.ErrLicenseRevoked
	}
	if lic.Status == licensing.StatusExpired || params.Now.After(lic.GraceUntil) {
		return licensing.ActivateStoreResult{License: lic}, licensing.ErrLicenseExpired
	}

	// Check if this installation_id is already actively bound anywhere.
	var existing licensing.InstallationRecord
	err = tx.QueryRow(ctx, `
		SELECT id, license_id, installation_id, installation_public_key, label, app_version,
		       status, last_entitlement_revision, activated_at, last_refreshed_at,
		       deactivated_at, deactivation_reason
		FROM installations
		WHERE installation_id = $1 AND status = 'active'
		FOR UPDATE
	`, params.InstallationID).Scan(
		&existing.ID, &existing.LicenseID, &existing.InstallationID, &existing.InstallationPublicKey,
		&existing.Label, &existing.AppVersion, &existing.Status, &existing.LastEntitlementRevision,
		&existing.ActivatedAt, &existing.LastRefreshedAt, &existing.DeactivatedAt, &existing.DeactivationReason,
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return licensing.ActivateStoreResult{}, err
	}

	if err == nil {
		if existing.LicenseID != lic.ID {
			return licensing.ActivateStoreResult{License: lic}, licensing.ErrInstallationAlreadyBound
		}
		// Idempotent re-activation on the same license.
		if params.Label != "" {
			existing.Label = params.Label
		}
		if params.AppVersion != "" {
			existing.AppVersion = params.AppVersion
		}
		if params.InstallationPublicKey != "" {
			existing.InstallationPublicKey = params.InstallationPublicKey
		}
		existing.LastRefreshedAt = params.Now
		existing.LastEntitlementRevision = lic.EntitlementRevision

		if _, err := tx.Exec(ctx, `
			UPDATE installations
			SET label = $1, app_version = $2, installation_public_key = $3,
			    last_refreshed_at = $4, last_entitlement_revision = $5, updated_at = $4
			WHERE id = $6
		`, existing.Label, existing.AppVersion, existing.InstallationPublicKey,
			params.Now, lic.EntitlementRevision, existing.ID); err != nil {
			return licensing.ActivateStoreResult{}, err
		}

		var activeCount int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM installations WHERE license_id = $1 AND status = 'active'
		`, lic.ID).Scan(&activeCount); err != nil {
			return licensing.ActivateStoreResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return licensing.ActivateStoreResult{}, err
		}
		return licensing.ActivateStoreResult{
			License:          lic,
			Installation:     existing,
			AlreadyActivated: true,
			ActiveSlotCount:  activeCount,
		}, nil
	}

	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM installations WHERE license_id = $1 AND status = 'active'
	`, lic.ID).Scan(&activeCount); err != nil {
		return licensing.ActivateStoreResult{}, err
	}
	if activeCount >= lic.MaxInstallations {
		return licensing.ActivateStoreResult{License: lic, ActiveSlotCount: activeCount}, licensing.ErrInstallationLimitReached
	}

	inst := licensing.InstallationRecord{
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

	_, err = tx.Exec(ctx, `
		INSERT INTO installations (
			id, license_id, installation_id, installation_public_key, label, app_version,
			status, last_entitlement_revision, activated_at, last_refreshed_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, 'active', $7, $8, $8, $8, $8)
	`, inst.ID, inst.LicenseID, inst.InstallationID, inst.InstallationPublicKey,
		inst.Label, inst.AppVersion, inst.LastEntitlementRevision, params.Now)
	if isUniqueViolation(err) {
		return licensing.ActivateStoreResult{License: lic}, licensing.ErrInstallationAlreadyBound
	}
	if err != nil {
		return licensing.ActivateStoreResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return licensing.ActivateStoreResult{}, err
	}

	return licensing.ActivateStoreResult{
		License:          lic,
		Installation:     inst,
		AlreadyActivated: false,
		ActiveSlotCount:  activeCount + 1,
	}, nil
}

func (s *PostgresStore) RefreshInstallation(ctx context.Context, licenseID, installationID, appVersion string, now time.Time) (licensing.RefreshStoreResult, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return licensing.RefreshStoreResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lic, err := scanLicense(tx.QueryRow(ctx, `
		SELECT id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		       status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		       entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		       created_at, updated_at
		FROM licenses
		WHERE id = $1
	`, licenseID))
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.RefreshStoreResult{}, licensing.ErrNotFound
	}
	if err != nil {
		return licensing.RefreshStoreResult{}, err
	}

	var inst licensing.InstallationRecord
	err = tx.QueryRow(ctx, `
		SELECT id, license_id, installation_id, installation_public_key, label, app_version,
		       status, last_entitlement_revision, activated_at, last_refreshed_at,
		       deactivated_at, deactivation_reason
		FROM installations
		WHERE license_id = $1 AND installation_id = $2
		ORDER BY (status = 'active') DESC, activated_at DESC
		LIMIT 1
		FOR UPDATE
	`, licenseID, installationID).Scan(
		&inst.ID, &inst.LicenseID, &inst.InstallationID, &inst.InstallationPublicKey,
		&inst.Label, &inst.AppVersion, &inst.Status, &inst.LastEntitlementRevision,
		&inst.ActivatedAt, &inst.LastRefreshedAt, &inst.DeactivatedAt, &inst.DeactivationReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.RefreshStoreResult{}, licensing.ErrInstallationNotActive
	}
	if err != nil {
		return licensing.RefreshStoreResult{}, err
	}

	if inst.Status == "active" {
		if appVersion != "" {
			inst.AppVersion = appVersion
		}
		inst.LastRefreshedAt = now
		inst.LastEntitlementRevision = lic.EntitlementRevision
		if _, err := tx.Exec(ctx, `
			UPDATE installations
			SET app_version = $1, last_refreshed_at = $2, last_entitlement_revision = $3, updated_at = $2
			WHERE id = $4
		`, inst.AppVersion, now, lic.EntitlementRevision, inst.ID); err != nil {
			return licensing.RefreshStoreResult{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return licensing.RefreshStoreResult{}, err
	}

	return licensing.RefreshStoreResult{
		License:            lic,
		Installation:       inst,
		InstallationActive: inst.Status == "active",
	}, nil
}

func (s *PostgresStore) DeactivateInstallation(ctx context.Context, licenseID, installationID, reason string, now time.Time) (time.Time, error) {
	t := now.UTC()
	tag, err := s.pool.Exec(ctx, `
		UPDATE installations
		SET status = 'deactivated', deactivated_at = $1, deactivation_reason = $2, updated_at = $1
		WHERE license_id = $3 AND installation_id = $4 AND status = 'active'
	`, t, reason, licenseID, installationID)
	if err != nil {
		return time.Time{}, err
	}
	if tag.RowsAffected() == 0 {
		return time.Time{}, licensing.ErrInstallationNotActive
	}
	return t, nil
}

func (s *PostgresStore) RevokeLicense(ctx context.Context, licenseID, reason string, now time.Time) (licensing.LicenseRecord, error) {
	t := now.UTC()
	row := s.pool.QueryRow(ctx, `
		UPDATE licenses
		SET status = 'revoked',
		    revoked_at = $1,
		    revoked_reason = $2,
		    entitlement_revision = entitlement_revision + 1,
		    updated_at = $1
		WHERE id = $3
		RETURNING id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		          status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		          entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		          created_at, updated_at
	`, t, reason, licenseID)
	lic, err := scanLicense(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.LicenseRecord{}, licensing.ErrNotFound
	}
	return lic, err
}

func (s *PostgresStore) UpdateLicense(ctx context.Context, licenseID string, update licensing.LicenseUpdate, now time.Time) (licensing.LicenseRecord, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return licensing.LicenseRecord{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lic, err := scanLicense(tx.QueryRow(ctx, `
		SELECT id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		       status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		       entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		       created_at, updated_at
		FROM licenses
		WHERE id = $1
		FOR UPDATE
	`, licenseID))
	if errors.Is(err, pgx.ErrNoRows) {
		return licensing.LicenseRecord{}, licensing.ErrNotFound
	}
	if err != nil {
		return licensing.LicenseRecord{}, err
	}

	if update.PlanCode != nil {
		lic.PlanCode = *update.PlanCode
	}
	if update.Status != nil {
		lic.Status = *update.Status
		if *update.Status != licensing.StatusRevoked {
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

	updated, err := scanLicense(tx.QueryRow(ctx, `
		UPDATE licenses
		SET plan_code = $1, status = $2, max_cameras = $3, max_installations = $4,
		    offline_grace_hours = $5, renewal_grace_hours = $6, expires_at = $7, grace_until = $8,
		    revoked_at = $9, revoked_reason = $10, entitlement_revision = $11, updated_at = $12
		WHERE id = $13
		RETURNING id, customer_id, COALESCE(subscription_id, ''), plan_code, key_prefix, key_hash,
		          status, max_cameras, max_installations, offline_grace_hours, renewal_grace_hours,
		          entitlement_revision, issued_at, expires_at, grace_until, revoked_at, revoked_reason,
		          created_at, updated_at
	`,
		string(lic.PlanCode), string(lic.Status), lic.MaxCameras, lic.MaxInstallations,
		lic.OfflineGraceHours, lic.RenewalGraceHours, lic.ExpiresAt, lic.GraceUntil,
		lic.RevokedAt, lic.RevokedReason, lic.EntitlementRevision, lic.UpdatedAt, licenseID,
	))
	if err != nil {
		return licensing.LicenseRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return licensing.LicenseRecord{}, err
	}
	return updated, nil
}

func (s *PostgresStore) UpsertSigningKey(ctx context.Context, rec licensing.PublicKeyRecord) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if rec.Status == "active" {
		if _, err := tx.Exec(ctx, `
			UPDATE signing_keys SET status = 'retired', retired_at = NOW()
			WHERE status = 'active' AND kid <> $1
		`, rec.KID); err != nil {
			return err
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO signing_keys (kid, algorithm, public_key_b64, status, created_at, activated_at)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $4 = 'active' THEN NOW() ELSE NULL END)
		ON CONFLICT (kid) DO UPDATE
		SET public_key_b64 = EXCLUDED.public_key_b64,
		    status = EXCLUDED.status,
		    activated_at = COALESCE(signing_keys.activated_at, EXCLUDED.activated_at)
	`, rec.KID, rec.Alg, rec.PublicKey, rec.Status, rec.CreatedAt)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) ListPublicKeys(ctx context.Context) ([]licensing.PublicKeyRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT kid, algorithm, public_key_b64, status, created_at
		FROM signing_keys
		WHERE status <> 'revoked'
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []licensing.PublicKeyRecord
	for rows.Next() {
		var rec licensing.PublicKeyRecord
		if err := rows.Scan(&rec.KID, &rec.Alg, &rec.PublicKey, &rec.Status, &rec.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RecordAuditEvent(ctx context.Context, ev licensing.AuditEvent) error {
	metaBytes := []byte("{}")
	if len(ev.Metadata) > 0 {
		if b, err := json.Marshal(ev.Metadata); err == nil {
			metaBytes = b
		}
	}
	var custID, licID any
	if ev.CustomerID != "" {
		custID = ev.CustomerID
	}
	if ev.LicenseID != "" {
		licID = ev.LicenseID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO license_audit_events (
			event_type, actor_type, actor_id, customer_id, license_id,
			installation_id, key_prefix, remote_ip, outcome, reason, metadata_json, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12)
	`,
		ev.EventType, ev.ActorType, ev.ActorID, custID, licID,
		ev.InstallationID, ev.KeyPrefix, ev.RemoteIP, ev.Outcome, ev.Reason, string(metaBytes), ev.CreatedAt,
	)
	return err
}

func (s *PostgresStore) ListAuditEvents(ctx context.Context, licenseID string, limit int) ([]licensing.AuditEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, event_type, actor_type, actor_id, COALESCE(customer_id, ''), COALESCE(license_id, ''),
		       installation_id, key_prefix, remote_ip, outcome, reason, metadata_json, created_at
		FROM license_audit_events
		WHERE ($1 = '' OR license_id = $1)
		ORDER BY created_at DESC, id DESC
		LIMIT $2
	`, licenseID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []licensing.AuditEvent
	for rows.Next() {
		var ev licensing.AuditEvent
		var metaRaw []byte
		if err := rows.Scan(
			&ev.ID, &ev.EventType, &ev.ActorType, &ev.ActorID, &ev.CustomerID, &ev.LicenseID,
			&ev.InstallationID, &ev.KeyPrefix, &ev.RemoteIP, &ev.Outcome, &ev.Reason, &metaRaw, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		if len(metaRaw) > 0 {
			_ = json.Unmarshal(metaRaw, &ev.Metadata)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func scanLicense(row pgx.Row) (licensing.LicenseRecord, error) {
	var lic licensing.LicenseRecord
	err := row.Scan(
		&lic.ID, &lic.CustomerID, &lic.SubscriptionID, &lic.PlanCode, &lic.KeyPrefix, &lic.KeyHash,
		&lic.Status, &lic.MaxCameras, &lic.MaxInstallations, &lic.OfflineGraceHours, &lic.RenewalGraceHours,
		&lic.EntitlementRevision, &lic.IssuedAt, &lic.ExpiresAt, &lic.GraceUntil, &lic.RevokedAt, &lic.RevokedReason,
		&lic.CreatedAt, &lic.UpdatedAt,
	)
	return lic, err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
