package licensing

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func samplePayload(now time.Time) EntitlementPayload {
	return EntitlementPayload{
		SchemaVersion:     SchemaVersion,
		Product:           ProductName,
		Audience:          AudienceLocal,
		EntitlementID:     "ent_01JWEEK1TEST0001",
		Revision:          3,
		LicenseID:         "lic_01JWEEK1TEST0001",
		CustomerID:        "cus_01JWEEK1TEST0001",
		InstallationID:    "inst_site_warehouse_01",
		PlanCode:          PlanFactory,
		Status:            StatusActive,
		Limits:            Limits{MaxCameras: 24, MaxInstallations: 1},
		IssuedAt:          now,
		NotBefore:         now,
		ExpiresAt:         now.Add(30 * 24 * time.Hour),
		OfflineValidUntil: now.Add(14 * 24 * time.Hour),
		GraceUntil:        now.Add(37 * 24 * time.Hour),
	}
}

func TestActivationKeyLifecycle(t *testing.T) {
	key1, err := GenerateActivationKey()
	if err != nil {
		t.Fatalf("GenerateActivationKey() failed: %v", err)
	}
	key2, err := GenerateActivationKey()
	if err != nil {
		t.Fatalf("GenerateActivationKey() second call failed: %v", err)
	}
	if key1 == key2 {
		t.Fatalf("expected unique random keys, got identical %q", key1)
	}
	if !strings.HasPrefix(key1, "FMX-") || len(key1) != 27 {
		t.Fatalf("unexpected key format %q (len=%d)", key1, len(key1))
	}

	// Normalization tolerates lowercase, extra spaces, and omitted hyphens.
	messy := "  " + strings.ToLower(strings.ReplaceAll(key1, "-", " ")) + " \n"
	canonical, formatted, err := NormalizeActivationKey(messy)
	if err != nil {
		t.Fatalf("NormalizeActivationKey(%q) failed: %v", messy, err)
	}
	if formatted != key1 {
		t.Fatalf("formatted key mismatch: got %q, want %q", formatted, key1)
	}
	if len(canonical) != 23 {
		t.Fatalf("canonical key length = %d, want 23", len(canonical))
	}

	hash1, prefix1, err := HashActivationKey(key1)
	if err != nil {
		t.Fatalf("HashActivationKey(key1) failed: %v", err)
	}
	hash2, prefix2, err := HashActivationKey(messy)
	if err != nil {
		t.Fatalf("HashActivationKey(messy) failed: %v", err)
	}
	if hash1 != hash2 || len(hash1) != 64 {
		t.Fatalf("expected identical 64-char SHA-256 hex hashes, got %q vs %q", hash1, hash2)
	}
	if prefix1 != prefix2 || prefix1 != key1[:9] {
		t.Fatalf("unexpected prefix: got %q vs %q, want %q", prefix1, prefix2, key1[:9])
	}

	redacted := RedactActivationKey(key1)
	if redacted != key1[:9]+"-*****-*****-*****" {
		t.Fatalf("unexpected redacted form %q", redacted)
	}
	if strings.Contains(redacted, key1[10:]) {
		t.Fatalf("redacted key leaked secret suffix: %q", redacted)
	}

	// Ambiguous characters (0, 1, I, O) must be rejected.
	for _, bad := range []string{
		"FMX-00000-AAAAA-BBBBB-CCCCC",
		"FMX-11111-AAAAA-BBBBB-CCCCC",
		"FMX-IIIII-AAAAA-BBBBB-CCCCC",
		"FMX-OOOOO-AAAAA-BBBBB-CCCCC",
		"BAD-AAAAA-BBBBB-CCCCC-DDDDD",
		"FMX-SHORT",
	} {
		if _, _, err := NormalizeActivationKey(bad); err == nil {
			t.Errorf("expected error for invalid activation key %q", bad)
		}
		if got := RedactActivationKey(bad); got != "<redacted-activation-key>" {
			t.Errorf("expected generic redaction for invalid key %q, got %q", bad, got)
		}
	}
}

func TestSigningKeyEncodingRoundTrip(t *testing.T) {
	pub, priv, err := GenerateSigningKeyPair()
	if err != nil {
		t.Fatalf("GenerateSigningKeyPair() failed: %v", err)
	}

	pubEncoded, err := EncodePublicKey(pub)
	if err != nil {
		t.Fatalf("EncodePublicKey() failed: %v", err)
	}
	pubDecoded, err := DecodePublicKey(pubEncoded)
	if err != nil {
		t.Fatalf("DecodePublicKey() failed: %v", err)
	}
	if !pub.Equal(pubDecoded) {
		t.Fatal("decoded public key does not match original")
	}

	pemBytes, err := EncodePrivateKeyPEM(priv)
	if err != nil {
		t.Fatalf("EncodePrivateKeyPEM() failed: %v", err)
	}
	privDecoded, err := DecodePrivateKeyPEM(pemBytes)
	if err != nil {
		t.Fatalf("DecodePrivateKeyPEM() failed: %v", err)
	}
	if !priv.Equal(privDecoded) {
		t.Fatal("decoded private key does not match original")
	}
}

func TestSignAndVerifyRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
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

	payload := samplePayload(now)
	env, err := signer.Sign(payload)
	if err != nil {
		t.Fatalf("Sign() failed: %v", err)
	}
	raw, err := MarshalEnvelope(env)
	if err != nil {
		t.Fatalf("MarshalEnvelope() failed: %v", err)
	}

	got, err := ring.VerifyRaw(raw, VerifyOptions{
		ExpectedInstallationID: payload.InstallationID,
		Now:                    now.Add(1 * time.Hour),
		MinRevision:            3,
	})
	if err != nil {
		t.Fatalf("VerifyRaw() failed: %v", err)
	}
	if got.LicenseID != payload.LicenseID || got.Limits.MaxCameras != 24 || got.Revision != 3 {
		t.Fatalf("verified payload mismatch: %+v", got)
	}
}

func TestVerifyRejectsTamperingAndPolicyViolations(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	pub1, priv1, _ := GenerateSigningKeyPair()
	pub2, priv2, _ := GenerateSigningKeyPair()

	signer1, _ := NewSigner("fmx-sign-2026-q4", priv1)
	signer2, _ := NewSigner("fmx-sign-2027-q1", priv2)

	ring, _ := NewKeyRing(map[string]ed25519.PublicKey{
		"fmx-sign-2026-q4": pub1,
		"fmx-sign-2027-q1": pub2,
	})

	payload := samplePayload(now)
	env, err := signer1.Sign(payload)
	if err != nil {
		t.Fatalf("Sign() failed: %v", err)
	}

	t.Run("tampered camera limit fails signature check", func(t *testing.T) {
		tampered := payload
		tampered.Limits.MaxCameras = 999
		tamperedBytes, _ := json.Marshal(tampered)
		badEnv := env
		badEnv.Payload = base64.RawURLEncoding.EncodeToString(tamperedBytes)
		if _, err := ring.VerifyEnvelope(badEnv, VerifyOptions{Now: now}); err == nil {
			t.Fatal("expected signature failure for tampered payload")
		}
	})

	t.Run("wrong algorithm rejected", func(t *testing.T) {
		badEnv := env
		badEnv.Alg = "HS256"
		if _, err := ring.VerifyEnvelope(badEnv, VerifyOptions{Now: now}); err == nil {
			t.Fatal("expected error for non-Ed25519 algorithm")
		}
	})

	t.Run("unknown key id rejected", func(t *testing.T) {
		badEnv := env
		badEnv.KID = "fmx-sign-unknown"
		if _, err := ring.VerifyEnvelope(badEnv, VerifyOptions{Now: now}); err == nil {
			t.Fatal("expected error for unknown kid")
		}
	})

	t.Run("wrong installation id rejected", func(t *testing.T) {
		if _, err := ring.VerifyEnvelope(env, VerifyOptions{
			ExpectedInstallationID: "inst_other_factory_99",
			Now:                    now,
		}); err == nil {
			t.Fatal("expected error for mismatched installation_id")
		}
	})

	t.Run("replayed older revision rejected", func(t *testing.T) {
		if _, err := ring.VerifyEnvelope(env, VerifyOptions{
			ExpectedInstallationID: payload.InstallationID,
			Now:                    now,
			MinRevision:            4,
		}); err == nil {
			t.Fatal("expected error for replayed older revision")
		}
	})

	t.Run("not_before clock skew tolerance enforced", func(t *testing.T) {
		// 10m early is within default 15m tolerance -> accepted.
		if _, err := ring.VerifyEnvelope(env, VerifyOptions{
			ExpectedInstallationID: payload.InstallationID,
			Now:                    now.Add(-10 * time.Minute),
		}); err != nil {
			t.Fatalf("expected 10m skew to be tolerated, got: %v", err)
		}
		// 20m early exceeds default 15m tolerance -> rejected.
		if _, err := ring.VerifyEnvelope(env, VerifyOptions{
			ExpectedInstallationID: payload.InstallationID,
			Now:                    now.Add(-20 * time.Minute),
		}); err == nil {
			t.Fatal("expected 20m future not_before to be rejected")
		}
	})

	t.Run("overlapping key rotation ring verifies new key", func(t *testing.T) {
		rotatedEnv, err := signer2.Sign(payload)
		if err != nil {
			t.Fatalf("Sign() with rotated key failed: %v", err)
		}
		if _, err := ring.VerifyEnvelope(rotatedEnv, VerifyOptions{
			ExpectedInstallationID: payload.InstallationID,
			Now:                    now,
		}); err != nil {
			t.Fatalf("VerifyEnvelope() with overlapping key failed: %v", err)
		}
	})

	t.Run("oversized envelope rejected", func(t *testing.T) {
		oversized := make([]byte, MaxEnvelopeBytes+1)
		if _, err := ring.VerifyRaw(oversized, VerifyOptions{Now: now}); err == nil {
			t.Fatal("expected oversized raw envelope to be rejected")
		}
	})

	t.Run("authoritative revocation after expiry can still be signed and verified", func(t *testing.T) {
		revokedAt := now.Add(40 * 24 * time.Hour)
		revPayload := samplePayload(now)
		revPayload.Revision = 5
		revPayload.Status = StatusRevoked
		revPayload.IssuedAt = revokedAt
		revPayload.RevokedAt = &revokedAt
		revPayload.RevokedReason = "chargeback"

		revEnv, err := signer1.Sign(revPayload)
		if err != nil {
			t.Fatalf("Sign(revoked) failed: %v", err)
		}
		verified, err := ring.VerifyEnvelope(revEnv, VerifyOptions{
			ExpectedInstallationID: revPayload.InstallationID,
			Now:                    revokedAt,
			MinRevision:            4,
		})
		if err != nil {
			t.Fatalf("VerifyEnvelope(revoked) failed: %v", err)
		}
		if got := EvaluateState(verified, revokedAt, true); got != StateRevoked {
			t.Fatalf("EvaluateState(revoked) = %q, want %q", got, StateRevoked)
		}
	})
}

func TestEvaluateStateTransitions(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	p := samplePayload(now)

	cases := []struct {
		name           string
		modify         func(*EntitlementPayload)
		at             time.Time
		cloudReachable bool
		want           LocalLicenseState
	}{
		{
			name:           "online within window is active",
			at:             now.Add(24 * time.Hour),
			cloudReachable: true,
			want:           StateActive,
		},
		{
			name:           "offline within offline window is offline_grace",
			at:             now.Add(10 * 24 * time.Hour),
			cloudReachable: false,
			want:           StateOfflineGrace,
		},
		{
			name:           "past offline window transitions to expired",
			at:             now.Add(15 * 24 * time.Hour),
			cloudReachable: false,
			want:           StateExpired,
		},
		{
			name: "past expires_at within grace_until and offline window is renewal_grace",
			modify: func(ep *EntitlementPayload) {
				ep.OfflineValidUntil = now.Add(40 * 24 * time.Hour)
			},
			at:             now.Add(32 * 24 * time.Hour),
			cloudReachable: true,
			want:           StateRenewalGrace,
		},
		{
			name: "past grace_until transitions to expired",
			modify: func(ep *EntitlementPayload) {
				ep.OfflineValidUntil = now.Add(40 * 24 * time.Hour)
			},
			at:             now.Add(38 * 24 * time.Hour),
			cloudReachable: true,
			want:           StateExpired,
		},
		{
			name: "authoritative revoked overrides everything",
			modify: func(ep *EntitlementPayload) {
				ep.Status = StatusRevoked
				rev := now
				ep.RevokedAt = &rev
			},
			at:             now,
			cloudReachable: true,
			want:           StateRevoked,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cur := p
			if tc.modify != nil {
				tc.modify(&cur)
			}
			if got := EvaluateState(cur, tc.at, tc.cloudReachable); got != tc.want {
				t.Fatalf("EvaluateState() = %q, want %q", got, tc.want)
			}
		})
	}
}
