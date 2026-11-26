package licensing

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestIssuer(t *testing.T, clock *time.Time) (*Issuer, *MemoryStore, *KeyRing) {
	t.Helper()
	pub, priv, err := GenerateSigningKeyPair()
	if err != nil {
		t.Fatalf("GenerateSigningKeyPair() failed: %v", err)
	}
	signer, err := NewSigner("fmx-sign-2026-q4", priv)
	if err != nil {
		t.Fatalf("NewSigner() failed: %v", err)
	}
	ring, err := NewKeyRing(map[string]ed25519.PublicKey{"fmx-sign-2026-q4": pub})
	if err != nil {
		t.Fatalf("NewKeyRing() failed: %v", err)
	}
	mem := NewMemoryStore()
	issuer, err := NewIssuer(context.Background(), mem, signer, ring, WithClock(func() time.Time {
		return *clock
	}))
	if err != nil {
		t.Fatalf("NewIssuer() failed: %v", err)
	}
	return issuer, mem, ring
}

func TestIssueActivateRefreshDeactivateFlow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	issuer, mem, ring := newTestIssuer(t, &now)

	cust, err := issuer.CreateCustomer(ctx, CreateCustomerInput{
		Email:       "Ops@AcmeFactory.lk",
		CompanyName: "Acme Factory Ltd",
		CountryCode: "LK",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() failed: %v", err)
	}
	if cust.Email != "ops@acmefactory.lk" {
		t.Fatalf("expected lowercased email, got %q", cust.Email)
	}

	issued, err := issuer.IssueLicense(ctx, IssueLicenseInput{
		CustomerID: cust.ID,
		PlanCode:   PlanFactory,
		ActorID:    "admin-1",
		RemoteIP:   "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("IssueLicense() failed: %v", err)
	}
	if issued.License.MaxCameras != 24 || issued.License.MaxInstallations != 1 {
		t.Fatalf("unexpected factory limits: %+v", issued.License)
	}
	if issued.License.KeyHash == issued.ActivationKey {
		t.Fatal("activation key must be stored hashed, never plaintext")
	}

	// Activate site 1 (using lowercase + spaces to prove normalization works).
	messyKey := strings.ToLower(strings.ReplaceAll(issued.ActivationKey, "-", " "))
	act1, err := issuer.Activate(ctx, ActivateRequest{
		ActivationKey:     messyKey,
		InstallationID:    "inst_factory_floor_01",
		InstallationLabel: "Main Warehouse",
		AppVersion:        "1.0.0",
	}, "10.0.0.10")
	if err != nil {
		t.Fatalf("Activate(site 1) failed: %v", err)
	}

	verified1, err := ring.VerifyEnvelope(act1.Envelope, VerifyOptions{
		ExpectedInstallationID: "inst_factory_floor_01",
		Now:                    now,
	})
	if err != nil {
		t.Fatalf("VerifyEnvelope(site 1) failed: %v", err)
	}
	if verified1.Limits.MaxCameras != 24 || verified1.Status != StatusActive {
		t.Fatalf("unexpected verified entitlement: %+v", verified1)
	}

	// Idempotent re-activation by the same site succeeds without consuming another slot.
	if _, err := issuer.Activate(ctx, ActivateRequest{
		ActivationKey:  issued.ActivationKey,
		InstallationID: "inst_factory_floor_01",
		AppVersion:     "1.0.1",
	}, "10.0.0.10"); err != nil {
		t.Fatalf("idempotent re-activation failed: %v", err)
	}

	// A second distinct site must be rejected because max_installations == 1.
	if _, err := issuer.Activate(ctx, ActivateRequest{
		ActivationKey:  issued.ActivationKey,
		InstallationID: "inst_factory_floor_02",
	}, "10.0.0.11"); !errors.Is(err, ErrInstallationLimitReached) {
		t.Fatalf("expected ErrInstallationLimitReached for site 2, got %v", err)
	}

	// Upgrade license cameras and verify Refresh delivers bumped revision & new limit.
	newMax := 48
	if _, err := mem.UpdateLicense(ctx, issued.License.ID, LicenseUpdate{MaxCameras: &newMax}, now.Add(time.Hour)); err != nil {
		t.Fatalf("UpdateLicense() failed: %v", err)
	}
	now = now.Add(6 * time.Hour)
	ref1, err := issuer.Refresh(ctx, act1.Envelope, RefreshRequest{
		InstallationID:  "inst_factory_floor_01",
		LicenseID:       issued.License.ID,
		CurrentRevision: verified1.Revision,
		AppVersion:      "1.0.1",
	}, "10.0.0.10")
	if err != nil {
		t.Fatalf("Refresh(site 1) failed: %v", err)
	}
	verifiedRef, err := ring.VerifyEnvelope(ref1.Envelope, VerifyOptions{
		ExpectedInstallationID: "inst_factory_floor_01",
		Now:                    now,
		MinRevision:            verified1.Revision + 1,
	})
	if err != nil {
		t.Fatalf("VerifyEnvelope(refreshed) failed: %v", err)
	}
	if verifiedRef.Limits.MaxCameras != 48 {
		t.Fatalf("expected upgraded max_cameras=48, got %d", verifiedRef.Limits.MaxCameras)
	}

	// Deactivate site 1 -> frees slot so replacement hardware (site 2) can activate.
	deact, err := issuer.Deactivate(ctx, ref1.Envelope, DeactivateRequest{
		InstallationID: "inst_factory_floor_01",
		LicenseID:      issued.License.ID,
		Reason:         "hardware_replacement",
	}, "10.0.0.10")
	if err != nil || !deact.Deactivated {
		t.Fatalf("Deactivate(site 1) failed: %v", err)
	}

	if _, err := issuer.Activate(ctx, ActivateRequest{
		ActivationKey:     issued.ActivationKey,
		InstallationID:    "inst_factory_floor_02",
		InstallationLabel: "Replacement Server",
	}, "10.0.0.11"); err != nil {
		t.Fatalf("Activate(site 2 after transfer) failed: %v", err)
	}

	// If deactivated site 1 tries to refresh again, cloud returns an authoritative
	// signed revoked entitlement so site 1 stops immediately.
	revRef, err := issuer.Refresh(ctx, ref1.Envelope, RefreshRequest{
		InstallationID:  "inst_factory_floor_01",
		LicenseID:       issued.License.ID,
		CurrentRevision: verifiedRef.Revision,
	}, "10.0.0.10")
	if err != nil {
		t.Fatalf("Refresh(deactivated site 1) failed: %v", err)
	}
	verifiedRev, err := ring.VerifyEnvelope(revRef.Envelope, VerifyOptions{
		ExpectedInstallationID: "inst_factory_floor_01",
		Now:                    now,
		MinRevision:            verifiedRef.Revision + 1,
	})
	if err != nil {
		t.Fatalf("VerifyEnvelope(deactivated refresh) failed: %v", err)
	}
	if EvaluateState(verifiedRev, now, true) != StateRevoked {
		t.Fatalf("expected StateRevoked for deactivated installation, got %q", EvaluateState(verifiedRev, now, true))
	}

	// Audit log must NEVER contain the plaintext activation key.
	events, err := issuer.AuditEvents(ctx, issued.License.ID, 50)
	if err != nil || len(events) < 4 {
		t.Fatalf("expected audit events, got len=%d err=%v", len(events), err)
	}
	for _, ev := range events {
		if strings.Contains(ev.KeyPrefix, issued.ActivationKey[10:]) || strings.Contains(ev.Reason, issued.ActivationKey) {
			t.Fatalf("audit event leaked activation key material: %+v", ev)
		}
	}
}

func TestConcurrentActivationEnforcesInstallationLimit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	issuer, _, _ := newTestIssuer(t, &now)

	cust, err := issuer.CreateCustomer(ctx, CreateCustomerInput{
		Email:       "scale@enterprise.lk",
		CompanyName: "Enterprise Sites",
	})
	if err != nil {
		t.Fatalf("CreateCustomer() failed: %v", err)
	}

	issued, err := issuer.IssueLicense(ctx, IssueLicenseInput{
		CustomerID:       cust.ID,
		PlanCode:         PlanEnterprise,
		MaxInstallations: 2,
	})
	if err != nil {
		t.Fatalf("IssueLicense() failed: %v", err)
	}

	const totalAttempts = 25
	var (
		wg          sync.WaitGroup
		succeeded   atomic.Int32
		limitDenied atomic.Int32
		otherErrs   atomic.Int32
	)

	start := make(chan struct{})
	for i := 0; i < totalAttempts; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := issuer.Activate(ctx, ActivateRequest{
				ActivationKey:  issued.ActivationKey,
				InstallationID: fmt.Sprintf("inst_concurrent_site_%02d", idx),
			}, "10.0.1.5")
			switch {
			case err == nil:
				succeeded.Add(1)
			case errors.Is(err, ErrInstallationLimitReached):
				limitDenied.Add(1)
			default:
				otherErrs.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if succeeded.Load() != 2 || limitDenied.Load() != totalAttempts-2 || otherErrs.Load() != 0 {
		t.Fatalf("atomic slot limit violated: succeeded=%d limitDenied=%d otherErrs=%d (want 2, %d, 0)",
			succeeded.Load(), limitDenied.Load(), otherErrs.Load(), totalAttempts-2)
	}
}

func TestRevokeLicensePropagatesAuthoritativelyOnRefresh(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	issuer, _, ring := newTestIssuer(t, &now)

	cust, _ := issuer.CreateCustomer(ctx, CreateCustomerInput{
		Email:       "revoke@example.com",
		CompanyName: "Revoke Test Corp",
	})
	issued, _ := issuer.IssueLicense(ctx, IssueLicenseInput{
		CustomerID: cust.ID,
		PlanCode:   PlanStarter,
	})
	act, err := issuer.Activate(ctx, ActivateRequest{
		ActivationKey:  issued.ActivationKey,
		InstallationID: "inst_revoke_site_01",
	}, "10.0.0.2")
	if err != nil {
		t.Fatalf("Activate() failed: %v", err)
	}

	if _, err := issuer.RevokeLicense(ctx, issued.License.ID, "chargeback", "admin-1", "127.0.0.1"); err != nil {
		t.Fatalf("RevokeLicense() failed: %v", err)
	}

	// New activation attempt on revoked license must fail with ErrLicenseRevoked.
	if _, err := issuer.Activate(ctx, ActivateRequest{
		ActivationKey:  issued.ActivationKey,
		InstallationID: "inst_revoke_site_02",
	}, "10.0.0.3"); !errors.Is(err, ErrLicenseRevoked) {
		t.Fatalf("expected ErrLicenseRevoked, got %v", err)
	}

	// Existing site refresh receives signed authoritative revoked entitlement.
	ref, err := issuer.Refresh(ctx, act.Envelope, RefreshRequest{
		InstallationID:  "inst_revoke_site_01",
		LicenseID:       issued.License.ID,
		CurrentRevision: 1,
	}, "10.0.0.2")
	if err != nil {
		t.Fatalf("Refresh() after revocation failed: %v", err)
	}
	payload, err := ring.VerifyEnvelope(ref.Envelope, VerifyOptions{
		ExpectedInstallationID: "inst_revoke_site_01",
		Now:                    now,
		MinRevision:            2,
	})
	if err != nil {
		t.Fatalf("VerifyEnvelope() failed: %v", err)
	}
	if payload.Status != StatusRevoked || payload.RevokedReason != "chargeback" {
		t.Fatalf("expected revoked payload with reason chargeback, got %+v", payload)
	}
}
