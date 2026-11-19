package licensing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Signer signs FiremeX entitlement payloads with a cloud-held Ed25519 private key.
type Signer struct {
	kid  string
	priv ed25519.PrivateKey
}

// NewSigner constructs an Ed25519 entitlement signer for a specific key ID.
func NewSigner(kid string, priv ed25519.PrivateKey) (*Signer, error) {
	kid = strings.TrimSpace(kid)
	if kid == "" {
		return nil, errors.New("signing key id (kid) is required")
	}
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid ed25519 private key length %d", len(priv))
	}
	privCopy := make(ed25519.PrivateKey, len(priv))
	copy(privCopy, priv)
	return &Signer{kid: kid, priv: privCopy}, nil
}

// KID returns the active key identifier attached to signed envelopes.
func (s *Signer) KID() string {
	return s.kid
}

// PublicKey returns the matching Ed25519 public key for verification distribution.
func (s *Signer) PublicKey() ed25519.PublicKey {
	return s.priv.Public().(ed25519.PublicKey)
}

// Sign validates payload, normalizes UTC timestamps, and returns a SignedEnvelope.
func (s *Signer) Sign(payload EntitlementPayload) (SignedEnvelope, error) {
	payload.NormalizeUTC()
	if err := payload.Validate(); err != nil {
		return SignedEnvelope{}, fmt.Errorf("invalid entitlement payload: %w", err)
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return SignedEnvelope{}, fmt.Errorf("marshal entitlement payload: %w", err)
	}

	sig := ed25519.Sign(s.priv, signingInput(payloadBytes))
	env := SignedEnvelope{
		Alg:     AlgorithmEd25519,
		KID:     s.kid,
		Payload: base64.RawURLEncoding.EncodeToString(payloadBytes),
		Sig:     base64.RawURLEncoding.EncodeToString(sig),
	}

	if _, err := MarshalEnvelope(env); err != nil {
		return SignedEnvelope{}, err
	}
	return env, nil
}

// KeyRing holds trusted Ed25519 verification keys indexed by kid so local
// installations can verify overlapping keys during zero-downtime key rotation.
type KeyRing struct {
	keys map[string]ed25519.PublicKey
}

// NewKeyRing validates and copies a map of kid -> Ed25519 public keys.
func NewKeyRing(keys map[string]ed25519.PublicKey) (*KeyRing, error) {
	if len(keys) == 0 {
		return nil, errors.New("at least one verification public key is required")
	}
	copied := make(map[string]ed25519.PublicKey, len(keys))
	for kid, pub := range keys {
		kid = strings.TrimSpace(kid)
		if kid == "" {
			return nil, errors.New("verification key id cannot be empty")
		}
		if len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("verification key %q has invalid length %d", kid, len(pub))
		}
		pubCopy := make(ed25519.PublicKey, len(pub))
		copy(pubCopy, pub)
		copied[kid] = pubCopy
	}
	return &KeyRing{keys: copied}, nil
}

// VerifyOptions configures strict verification checks for a signed entitlement.
type VerifyOptions struct {
	// ExpectedInstallationID binds verification to a single local site when non-empty.
	ExpectedInstallationID string
	// Now sets the verification clock (defaults to time.Now().UTC() when zero).
	Now time.Time
	// ClockSkewTolerance allows minor NTP drift on NotBefore (defaults to DefaultClockSkewTolerance).
	ClockSkewTolerance time.Duration
	// MinRevision rejects replay of older entitlement revisions when > 0.
	MinRevision int64
}

// VerifyRaw decodes and verifies a raw JSON SignedEnvelope.
func (r *KeyRing) VerifyRaw(raw []byte, opts VerifyOptions) (EntitlementPayload, error) {
	env, err := UnmarshalEnvelope(raw)
	if err != nil {
		return EntitlementPayload{}, err
	}
	return r.VerifyEnvelope(env, opts)
}

// VerifyEnvelope performs cryptographic signature verification BEFORE trusting
// any JSON payload fields, then validates schema, binding, revision, and time bounds.
func (r *KeyRing) VerifyEnvelope(env SignedEnvelope, opts VerifyOptions) (EntitlementPayload, error) {
	var zero EntitlementPayload

	if env.Alg != AlgorithmEd25519 {
		return zero, fmt.Errorf("unsupported algorithm %q", env.Alg)
	}
	pub, ok := r.keys[env.KID]
	if !ok {
		return zero, fmt.Errorf("unknown or untrusted key id %q", env.KID)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(env.Payload)
	if err != nil {
		return zero, fmt.Errorf("decode payload: %w", err)
	}
	if len(payloadBytes) == 0 || len(payloadBytes) > MaxEnvelopeBytes {
		return zero, fmt.Errorf("invalid payload length %d", len(payloadBytes))
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(env.Sig)
	if err != nil {
		return zero, fmt.Errorf("decode signature: %w", err)
	}
	if len(sigBytes) != ed25519.SignatureSize {
		return zero, fmt.Errorf("invalid signature length %d", len(sigBytes))
	}

	if !ed25519.Verify(pub, signingInput(payloadBytes), sigBytes) {
		return zero, errors.New("entitlement signature verification failed")
	}

	var payload EntitlementPayload
	dec := json.NewDecoder(bytes.NewReader(payloadBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return zero, fmt.Errorf("decode verified payload JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return zero, errors.New("unexpected trailing data in payload JSON")
	}

	payload.NormalizeUTC()
	if err := payload.Validate(); err != nil {
		return zero, fmt.Errorf("invalid entitlement claims: %w", err)
	}

	if opts.ExpectedInstallationID != "" {
		if subtle.ConstantTimeCompare([]byte(payload.InstallationID), []byte(opts.ExpectedInstallationID)) != 1 {
			return zero, errors.New("entitlement installation_id does not match this installation")
		}
	}

	if opts.MinRevision > 0 && payload.Revision < opts.MinRevision {
		return zero, fmt.Errorf("entitlement revision %d is older than accepted revision %d", payload.Revision, opts.MinRevision)
	}

	now := opts.Now.UTC()
	if opts.Now.IsZero() {
		now = time.Now().UTC()
	}
	skew := opts.ClockSkewTolerance
	if skew == 0 {
		skew = DefaultClockSkewTolerance
	}
	if payload.NotBefore.After(now.Add(skew)) {
		return zero, fmt.Errorf("entitlement is not valid before %s", payload.NotBefore.Format(time.RFC3339))
	}

	return payload, nil
}

// EvaluateState maps a cryptographically verified EntitlementPayload and current
// connectivity state into the effective local runtime state defined in
// docs/license-lifecycle.md §5.
func EvaluateState(payload EntitlementPayload, now time.Time, cloudReachable bool) LocalLicenseState {
	now = now.UTC()

	if payload.Status == StatusRevoked {
		return StateRevoked
	}
	if payload.Status == StatusExpired {
		return StateExpired
	}
	if now.After(payload.OfflineValidUntil) {
		return StateExpired
	}
	if now.After(payload.GraceUntil) {
		return StateExpired
	}
	if payload.Status == StatusRenewalGrace || now.After(payload.ExpiresAt) {
		return StateRenewalGrace
	}
	if !cloudReachable {
		return StateOfflineGrace
	}
	return StateActive
}

func signingInput(payloadBytes []byte) []byte {
	msg := make([]byte, len(SignatureDomain)+len(payloadBytes))
	copy(msg, SignatureDomain)
	copy(msg[len(SignatureDomain):], payloadBytes)
	return msg
}
