package licensing

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Activate exchanges a customer's activation key for a signed installation
// entitlement, atomically enforcing max_installations and recording an audit event.
func (i *Issuer) Activate(ctx context.Context, req ActivateRequest, remoteIP string) (ActivateResponse, error) {
	now := i.now()
	installID := strings.TrimSpace(req.InstallationID)
	if err := validateInstallationID(installID); err != nil {
		i.recordFailedActivation(ctx, "", "", installID, RedactActivationKey(req.ActivationKey), remoteIP, err.Error())
		return ActivateResponse{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	keyHash, keyPrefix, err := HashActivationKey(req.ActivationKey)
	if err != nil {
		i.recordFailedActivation(ctx, "", "", installID, "", remoteIP, "malformed_activation_key")
		return ActivateResponse{}, ErrInvalidKey
	}

	res, err := i.store.ActivateInstallation(ctx, ActivateParams{
		KeyHash:               keyHash,
		InstallationRecordID:  newID("instrec"),
		InstallationID:        installID,
		InstallationPublicKey: strings.TrimSpace(req.InstallationPublicKey),
		Label:                 truncate(strings.TrimSpace(req.InstallationLabel), 120),
		AppVersion:            truncate(strings.TrimSpace(req.AppVersion), 64),
		Now:                   now,
	})
	if err != nil {
		i.recordFailedActivation(ctx, res.License.CustomerID, res.License.ID, installID, keyPrefix, remoteIP, err.Error())
		return ActivateResponse{}, err
	}

	env, err := i.SignEntitlement(res.License, installID, now, false, "")
	if err != nil {
		return ActivateResponse{}, err
	}

	_ = i.store.RecordAuditEvent(ctx, AuditEvent{
		EventType:      "activation_succeeded",
		ActorType:      "installation",
		ActorID:        installID,
		CustomerID:     res.License.CustomerID,
		LicenseID:      res.License.ID,
		InstallationID: installID,
		KeyPrefix:      res.License.KeyPrefix,
		RemoteIP:       remoteIP,
		Outcome:        "success",
		Metadata: map[string]any{
			"already_activated": res.AlreadyActivated,
			"active_slots":      res.ActiveSlotCount,
			"max_installations": res.License.MaxInstallations,
			"revision":          res.License.EntitlementRevision,
			"app_version":       truncate(strings.TrimSpace(req.AppVersion), 64),
		},
		CreatedAt: now,
	})

	return ActivateResponse{
		Envelope:            env,
		RefreshAfterSeconds: int64(i.refreshInterval.Seconds()),
	}, nil
}

// Refresh verifies the installation's existing signed entitlement and issues a
// fresh signed entitlement reflecting any renewals, plan changes, expiry, or
// authoritative revocation.
func (i *Issuer) Refresh(ctx context.Context, currentEnv SignedEnvelope, req RefreshRequest, remoteIP string) (RefreshResponse, error) {
	now := i.now()
	installID := strings.TrimSpace(req.InstallationID)
	licenseID := strings.TrimSpace(req.LicenseID)
	if err := validateInstallationID(installID); err != nil || licenseID == "" {
		return RefreshResponse{}, fmt.Errorf("%w: installation_id and license_id are required", ErrInvalidInput)
	}

	verified, err := i.ring.VerifyEnvelope(currentEnv, VerifyOptions{
		ExpectedInstallationID: installID,
		Now:                    now,
	})
	if err != nil || verified.LicenseID != licenseID {
		_ = i.store.RecordAuditEvent(ctx, AuditEvent{
			EventType:      "refresh_denied",
			ActorType:      "installation",
			ActorID:        installID,
			LicenseID:      licenseID,
			InstallationID: installID,
			RemoteIP:       remoteIP,
			Outcome:        "denied",
			Reason:         "invalid_entitlement_credential",
			CreatedAt:      now,
		})
		return RefreshResponse{}, ErrUnauthorized
	}

	res, err := i.store.RefreshInstallation(ctx, licenseID, installID, truncate(strings.TrimSpace(req.AppVersion), 64), now)
	if err != nil {
		_ = i.store.RecordAuditEvent(ctx, AuditEvent{
			EventType:      "refresh_denied",
			ActorType:      "installation",
			ActorID:        installID,
			CustomerID:     verified.CustomerID,
			LicenseID:      licenseID,
			InstallationID: installID,
			RemoteIP:       remoteIP,
			Outcome:        "denied",
			Reason:         err.Error(),
			CreatedAt:      now,
		})
		return RefreshResponse{}, err
	}

	// If the installation was deactivated/revoked in the portal or via another
	// admin path, deliver an authoritative signed revoked entitlement so the
	// local node immediately reflects the state instead of treating it as a
	// transient network error.
	forceRevoked := !res.InstallationActive
	revokeReason := ""
	if forceRevoked {
		revokeReason = res.Installation.DeactivationReason
		if revokeReason == "" {
			revokeReason = "installation_deactivated"
		}
		if res.License.EntitlementRevision <= verified.Revision {
			res.License.EntitlementRevision = verified.Revision + 1
		}
	}

	env, err := i.SignEntitlement(res.License, installID, now, forceRevoked, revokeReason)
	if err != nil {
		return RefreshResponse{}, err
	}

	_ = i.store.RecordAuditEvent(ctx, AuditEvent{
		EventType:      "refresh_succeeded",
		ActorType:      "installation",
		ActorID:        installID,
		CustomerID:     res.License.CustomerID,
		LicenseID:      res.License.ID,
		InstallationID: installID,
		KeyPrefix:      res.License.KeyPrefix,
		RemoteIP:       remoteIP,
		Outcome:        "success",
		Metadata: map[string]any{
			"installation_active": res.InstallationActive,
			"license_status":      res.License.Status,
			"revision":            res.License.EntitlementRevision,
		},
		CreatedAt: now,
	})

	return RefreshResponse{
		Envelope:            env,
		RefreshAfterSeconds: int64(i.refreshInterval.Seconds()),
	}, nil
}

// Deactivate verifies the caller's signed entitlement and releases its active
// installation slot so the license can be transferred to replacement hardware.
func (i *Issuer) Deactivate(ctx context.Context, currentEnv SignedEnvelope, req DeactivateRequest, remoteIP string) (DeactivateResponse, error) {
	now := i.now()
	installID := strings.TrimSpace(req.InstallationID)
	licenseID := strings.TrimSpace(req.LicenseID)
	if err := validateInstallationID(installID); err != nil || licenseID == "" {
		return DeactivateResponse{}, fmt.Errorf("%w: installation_id and license_id are required", ErrInvalidInput)
	}

	verified, err := i.ring.VerifyEnvelope(currentEnv, VerifyOptions{
		ExpectedInstallationID: installID,
		Now:                    now,
	})
	if err != nil || verified.LicenseID != licenseID {
		return DeactivateResponse{}, ErrUnauthorized
	}

	reason := truncate(strings.TrimSpace(req.Reason), 200)
	if reason == "" {
		reason = "self_service_deactivation"
	}

	deactivatedAt, err := i.store.DeactivateInstallation(ctx, licenseID, installID, reason, now)
	if err != nil {
		return DeactivateResponse{}, err
	}

	_ = i.store.RecordAuditEvent(ctx, AuditEvent{
		EventType:      "installation_deactivated",
		ActorType:      "installation",
		ActorID:        installID,
		CustomerID:     verified.CustomerID,
		LicenseID:      licenseID,
		InstallationID: installID,
		RemoteIP:       remoteIP,
		Outcome:        "success",
		Reason:         reason,
		CreatedAt:      now,
	})

	return DeactivateResponse{
		Deactivated:   true,
		DeactivatedAt: deactivatedAt,
	}, nil
}

func (i *Issuer) recordFailedActivation(ctx context.Context, customerID, licenseID, installID, keyPrefix, remoteIP, reason string) {
	_ = i.store.RecordAuditEvent(ctx, AuditEvent{
		EventType:      "activation_failed",
		ActorType:      "installation",
		ActorID:        installID,
		CustomerID:     customerID,
		LicenseID:      licenseID,
		InstallationID: installID,
		KeyPrefix:      keyPrefix,
		RemoteIP:       remoteIP,
		Outcome:        "denied",
		Reason:         reason,
		CreatedAt:      i.now(),
	})
}

func validateInstallationID(id string) error {
	if len(id) < 4 || len(id) > 128 {
		return errors.New("installation_id must be between 4 and 128 characters")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= 0x20 || c >= 0x7F {
			return errors.New("installation_id must contain visible ASCII characters without spaces")
		}
	}
	return nil
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
