package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/firemex/cloud/internal/licensing"
)

func setupTestHTTPServer(t *testing.T, activateLimit int) (*httptest.Server, string) {
	t.Helper()
	pub, priv, err := licensing.GenerateSigningKeyPair()
	if err != nil {
		t.Fatalf("GenerateSigningKeyPair() failed: %v", err)
	}
	signer, err := licensing.NewSigner("fmx-sign-2026-q4", priv)
	if err != nil {
		t.Fatalf("NewSigner() failed: %v", err)
	}
	ring, err := licensing.NewKeyRing(map[string]ed25519.PublicKey{"fmx-sign-2026-q4": pub})
	if err != nil {
		t.Fatalf("NewKeyRing() failed: %v", err)
	}
	mem := licensing.NewMemoryStore()
	issuer, err := licensing.NewIssuer(context.Background(), mem, signer, ring)
	if err != nil {
		t.Fatalf("NewIssuer() failed: %v", err)
	}

	const adminToken = "test-super-secret-admin-token-123456"
	srv := NewServer(issuer, ServerOptions{
		AdminToken:     adminToken,
		ActivatePerMin: activateLimit,
		RefreshPerMin:  60,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, adminToken
}

func doJSON(t *testing.T, method, url string, headers map[string]string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, respBytes
}

func TestCloudAPIEndToEndFlow(t *testing.T) {
	ts, adminToken := setupTestHTTPServer(t, 20)
	adminHeaders := map[string]string{"Authorization": "Bearer " + adminToken}

	// 1. Health endpoint works publicly.
	resp, _ := doJSON(t, http.MethodGet, ts.URL+"/healthz", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}

	// 2. Public keys endpoint exposes Ed25519 verification key.
	resp, body := doJSON(t, http.MethodGet, ts.URL+"/v1/keys/public", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/keys/public status = %d, want 200", resp.StatusCode)
	}
	var pubSet licensing.PublicKeySetResponse
	if err := json.Unmarshal(body, &pubSet); err != nil || len(pubSet.Keys) != 1 {
		t.Fatalf("unexpected public keys response: %s", string(body))
	}
	pubKey, err := licensing.DecodePublicKey(pubSet.Keys[0].PublicKey)
	if err != nil {
		t.Fatalf("DecodePublicKey() failed: %v", err)
	}
	localRing, err := licensing.NewKeyRing(map[string]ed25519.PublicKey{pubSet.Keys[0].KID: pubKey})
	if err != nil {
		t.Fatalf("NewKeyRing() failed: %v", err)
	}

	// 3. Admin routes reject unauthenticated calls.
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/v1/admin/customers", nil, map[string]any{
		"email":        "unauth@example.com",
		"company_name": "Nope",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin POST status = %d, want 401", resp.StatusCode)
	}

	// 4. Create customer and issue a Starter license.
	resp, body = doJSON(t, http.MethodPost, ts.URL+"/v1/admin/customers", adminHeaders, map[string]any{
		"email":        "safety@ceylonwarehouses.lk",
		"company_name": "Ceylon Warehouses",
		"country_code": "LK",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create customer status = %d body=%s", resp.StatusCode, string(body))
	}
	var cust licensing.CustomerRecord
	_ = json.Unmarshal(body, &cust)

	resp, body = doJSON(t, http.MethodPost, ts.URL+"/v1/admin/licenses", adminHeaders, map[string]any{
		"customer_id": cust.ID,
		"plan_code":   "starter",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("issue license status = %d body=%s", resp.StatusCode, string(body))
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on license issuance, got %q", resp.Header.Get("Cache-Control"))
	}
	var issued licensing.IssuedLicense
	_ = json.Unmarshal(body, &issued)

	// 5. Activate local site over HTTP and verify signature using public key fetched in step 2.
	resp, body = doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/activate", nil, licensing.ActivateRequest{
		ActivationKey:     issued.ActivationKey,
		InstallationID:    "inst_colombo_site_a",
		InstallationLabel: "Colombo Depot A",
		AppVersion:        "1.0.0",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("activate status = %d body=%s", resp.StatusCode, string(body))
	}
	var actResp licensing.ActivateResponse
	_ = json.Unmarshal(body, &actResp)

	verified, err := localRing.VerifyEnvelope(actResp.Envelope, licensing.VerifyOptions{
		ExpectedInstallationID: "inst_colombo_site_a",
		Now:                    time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("local verification of HTTP activation envelope failed: %v", err)
	}
	if verified.Limits.MaxCameras != 8 || verified.PlanCode != licensing.PlanStarter {
		t.Fatalf("unexpected verified claims: %+v", verified)
	}

	// 6. Refresh requires valid entitlement credential header.
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/refresh", nil, licensing.RefreshRequest{
		InstallationID:  "inst_colombo_site_a",
		LicenseID:       issued.License.ID,
		CurrentRevision: verified.Revision,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("refresh without credential status = %d, want 401", resp.StatusCode)
	}

	rawEnv, _ := licensing.MarshalEnvelope(actResp.Envelope)
	entHeader := map[string]string{
		EntitlementHeader: base64.RawURLEncoding.EncodeToString(rawEnv),
	}
	resp, body = doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/refresh", entHeader, licensing.RefreshRequest{
		InstallationID:  "inst_colombo_site_a",
		LicenseID:       issued.License.ID,
		CurrentRevision: verified.Revision,
		AppVersion:      "1.0.2",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status = %d body=%s", resp.StatusCode, string(body))
	}

	// 7. Deactivate site A and verify site B can now activate.
	resp, body = doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/deactivate", entHeader, licensing.DeactivateRequest{
		InstallationID: "inst_colombo_site_a",
		LicenseID:      issued.License.ID,
		Reason:         "moving_to_new_host",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deactivate status = %d body=%s", resp.StatusCode, string(body))
	}

	resp, body = doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/activate", nil, licensing.ActivateRequest{
		ActivationKey:  issued.ActivationKey,
		InstallationID: "inst_colombo_site_b",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("site B activate after deactivation status = %d body=%s", resp.StatusCode, string(body))
	}

	// 8. Audit trail endpoint must redact activation key completely.
	resp, body = doJSON(t, http.MethodGet, ts.URL+"/v1/admin/licenses/"+issued.License.ID+"/audit", adminHeaders, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit endpoint status = %d body=%s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), issued.ActivationKey) {
		t.Fatalf("audit response leaked raw activation key: %s", string(body))
	}
}

func TestActivateRateLimiting(t *testing.T) {
	ts, _ := setupTestHTTPServer(t, 3)

	for i := 0; i < 3; i++ {
		resp, _ := doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/activate", nil, licensing.ActivateRequest{
			ActivationKey:  "FMX-AAAAA-BBBBB-CCCCC-DDDDD",
			InstallationID: "inst_bruteforce_test",
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, resp.StatusCode)
		}
	}

	// 4th attempt within the same minute must be rate-limited.
	resp, _ := doJSON(t, http.MethodPost, ts.URL+"/v1/licenses/activate", nil, licensing.ActivateRequest{
		ActivationKey:  "FMX-AAAAA-BBBBB-CCCCC-DDDDD",
		InstallationID: "inst_bruteforce_test",
	})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4th attempt status = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}
}
