package licensing

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

const (
	// ActivationKeyPrefix identifies FiremeX commercial activation keys.
	ActivationKeyPrefix = "FMX"

	// ActivationKeyAlphabet is an unambiguous 32-character Crockford-style base32
	// alphabet (omits 0, 1, I, O to prevent transcription mistakes).
	ActivationKeyAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

	// ActivationKeyBodyLen gives 20 * 5 = 100 bits of CSPRNG entropy.
	ActivationKeyBodyLen = 20

	activationKeyHashDomain = "firemex-activation-key-v1:"
)

// GenerateActivationKey creates an unpredictable activation key formatted as
// FMX-XXXXX-XXXXX-XXXXX-XXXXX using crypto/rand.
func GenerateActivationKey() (string, error) {
	buf := make([]byte, ActivationKeyBodyLen)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}

	var body [ActivationKeyBodyLen]byte
	for i, b := range buf {
		// len(ActivationKeyAlphabet) == 32 divides 256 evenly, so b&0x1F is unbiased.
		body[i] = ActivationKeyAlphabet[b&0x1F]
	}

	return formatActivationKeyBody(string(body[:])), nil
}

// NormalizeActivationKey strips whitespace and hyphens, validates the FMX prefix
// and unambiguous base32 alphabet, and returns both canonical ("FMX...") and
// formatted ("FMX-XXXXX-XXXXX-XXXXX-XXXXX") forms.
func NormalizeActivationKey(raw string) (canonical string, formatted string, err error) {
	cleaned := strings.ToUpper(strings.TrimSpace(raw))
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")

	expectedLen := len(ActivationKeyPrefix) + ActivationKeyBodyLen
	if len(cleaned) != expectedLen || !strings.HasPrefix(cleaned, ActivationKeyPrefix) {
		return "", "", errors.New("invalid activation key format")
	}

	body := cleaned[len(ActivationKeyPrefix):]
	for i := 0; i < len(body); i++ {
		if !strings.ContainsRune(ActivationKeyAlphabet, rune(body[i])) {
			return "", "", errors.New("activation key contains invalid characters")
		}
	}

	return cleaned, formatActivationKeyBody(body), nil
}

// HashActivationKey normalizes a raw key and returns its domain-separated
// SHA-256 hex digest along with the safe 9-character lookup prefix ("FMX-XXXXX").
func HashActivationKey(raw string) (hashHex string, prefix string, err error) {
	canonical, formatted, err := NormalizeActivationKey(raw)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(activationKeyHashDomain + canonical))
	return hex.EncodeToString(sum[:]), formatted[:9], nil
}

// RedactActivationKey returns a log-safe masked representation of a key.
// It never returns secret segments, even for malformed inputs.
func RedactActivationKey(raw string) string {
	_, formatted, err := NormalizeActivationKey(raw)
	if err != nil {
		return "<redacted-activation-key>"
	}
	return formatted[:9] + "-*****-*****-*****"
}

func formatActivationKeyBody(body string) string {
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		ActivationKeyPrefix,
		body[0:5],
		body[5:10],
		body[10:15],
		body[15:20],
	)
}

// GenerateSigningKeyPair generates a fresh Ed25519 key pair for signing
// commercial entitlements.
func GenerateSigningKeyPair() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate ed25519 key pair: %w", err)
	}
	return pub, priv, nil
}

// EncodePublicKey encodes an Ed25519 public key as raw unpadded base64url.
func EncodePublicKey(pub ed25519.PublicKey) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", fmt.Errorf("invalid ed25519 public key length %d", len(pub))
	}
	return base64.RawURLEncoding.EncodeToString(pub), nil
}

// DecodePublicKey decodes a raw unpadded base64url Ed25519 public key.
func DecodePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid ed25519 public key length %d (want %d)", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

// EncodePrivateKeyPEM serializes an Ed25519 private key in PKCS#8 PEM format
// for storage in a restricted secret manager (never commit to source control).
func EncodePrivateKeyPEM(priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid ed25519 private key length %d", len(priv))
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal pkcs8 private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	}), nil
}

// DecodePrivateKeyPEM loads a PKCS#8 PEM-encoded Ed25519 private key.
func DecodePrivateKeyPEM(pemBytes []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("no PEM block found in private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse pkcs8 private key: %w", err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("PEM key is not an Ed25519 private key")
	}
	return priv, nil
}
