# FiremeX License Lifecycle & Entitlement Contract

> **Scope:** Week 1 foundational specification (`P7-01`, `P7-02`). Defines entity boundaries, plan limits, cryptographic entitlement format, activation key format, offline/grace state machine, transfer/recovery rules, and signing-key rotation.
>
> **Core principle:** FiremeX detection runs locally on the customer's site. The cloud licensing service never sits in the per-frame detection path and never receives camera frames, incident snapshots, or local operator credentials.

---

## 1. Entity Separation Model

Commercial SaaS entities live in a **dedicated cloud database** and are strictly separated from local site entities.

| Domain | Entity | Purpose | Storage |
|---|---|---|---|
| **Cloud SaaS** | `Plan` | Server-controlled commercial tier and limit defaults | Cloud PostgreSQL |
| **Cloud SaaS** | `Customer` | Purchasing organization's cloud account (billing & portal login) | Cloud PostgreSQL |
| **Cloud SaaS** | `Subscription` | Provider-agnostic billing lifecycle linked to a customer and plan | Cloud PostgreSQL |
| **Cloud SaaS** | `License` | Commercial entitlement grant with hashed activation key and revision counter | Cloud PostgreSQL |
| **Cloud SaaS** | `Installation` | Bound local FiremeX deployment (one site per active binding) | Cloud PostgreSQL |
| **Cloud SaaS** | `SigningKey` | Public-key registry and rotation metadata (private keys stay in secret/KMS storage) | Cloud PostgreSQL + Secret Store |
| **Cloud SaaS** | `LicenseAuditEvent` | Append-only audit log for issuance, activation, refresh, transfer, revocation, and failures | Cloud PostgreSQL |
| **Local Site** | `Organization` / `User` | Local site administrators and operators | Local PostgreSQL |
| **Local Site** | `InstallationIdentity` | Persistent random UUID (and optional installation Ed25519 key pair) stored in local data dir | Local persistent storage |
| **Local Site** | `CachedEntitlement` | Last verified signed entitlement envelope persisted atomically on disk / local DB | Local persistent storage |

**Hard security boundary:**
- Local session authentication uses `JWT_SECRET` (symmetric HMAC) for local operator sessions only.
- Commercial entitlements **never** use `JWT_SECRET`. They are signed by the cloud with an **Ed25519 private key** and verified locally using embedded/configured **Ed25519 public keys**.

---

## 2. Plan Catalog & Camera Counting Policy

All plan entitlements are mapped server-side by stable `plan_code`. Client requests never dictate limits or pricing.

| Plan Code | Display Name | Max Active AI Cameras | Max Active Installations | Offline Grace Window | Renewal Grace Window | Notes |
|---|---|---:|---:|---:|---:|---|
| `pilot` | Pilot / Trial | 4 | 1 | 72 hours (3 days) | 0 hours | Signed time-boxed trial issued manually or via pilot onboarding. Never use a hidden production bypass. |
| `starter` | Starter Site | 8 | 1 | 168 hours (7 days) | 72 hours (3 days) | Small warehouse or single commercial floor. |
| `factory` | Factory Operations | 24 | 1 | 336 hours (14 days) | 168 hours (7 days) | Standard factory / multi-zone warehouse. |
| `enterprise` | Enterprise Site | 64 | 3 | 336 hours (14 days) | 168 hours (7 days) | Large facility or multi-installation site; custom overrides supported per license record. |

*(Final commercial prices and currencies are configured per market during Phase 8 billing onboarding and stored in the cloud `plans` table.)*

### 2.1 Camera Limit Counting Rule (`P7-07`)

One consistent rule applies across the local backend API, camera management UI, and background detection worker:

- **What is counted:** Cameras enrolled in the local installation that have **AI monitoring enabled** (`ai_enabled = true` and not soft-deleted).
- **What is not blocked:** Saving a camera for live viewing only (`ai_enabled = false`) does not consume an AI analysis slot.
- **Enforcement points:**
  1. `POST /api/cameras` and `PATCH /api/cameras/:id` reject enabling AI monitoring if active AI-enabled cameras would exceed `entitlement.limits.max_cameras`.
  2. The background detection worker checks the verified entitlement on every scheduling cycle and never analyzes more than `max_cameras` enabled cameras.
- **Plan downgrade behavior:** If a renewed entitlement lowers `max_cameras` below the number of currently AI-enabled cameras, FiremeX **never silently guesses which cameras to turn off**. Instead:
  - The local installation enters a visible `limit_exceeded` warning state in the admin UI.
  - Existing monitoring continues during a short admin remediation window (or pauses new enrollments) while explicitly prompting an administrator to choose which cameras stay AI-enabled within the new limit.

---

## 3. Activation Key Specification (`P7-03`)

- **Format:** `FMX-XXXXX-XXXXX-XXXXX-XXXXX`
  - Prefix: `FMX-`
  - Body: 20 characters from unambiguous Crockford-style base32 alphabet `ABCDEFGHJKLMNPQRSTUVWXYZ23456789` (excludes `0`, `1`, `I`, `O` to avoid transcription mistakes).
  - Entropy: $20 \times 5 = 100$ bits generated exclusively via `crypto/rand`.
- **Normalization:** Trim whitespace, uppercase, strip hyphens/spaces before hashing so minor formatting differences succeed cleanly.
- **Storage:** The cloud stores **only**:
  - `key_hash`: `hex(SHA-256("firemex-activation-key-v1:" || canonical_key))` (indexed `UNIQUE`)
  - `key_prefix`: first 9 characters (`FMX-XXXXX`) for support lookup and customer portal identification.
- **Display & Logging:** The full plaintext activation key is shown once on issuance (and/or delivered via the customer portal / transactional email per policy). Logs, metrics, and support bundles **must always redact** keys to `FMX-XXXXX-*****-*****-*****`.

---

## 4. Cryptographic Entitlement Envelope (`P7-02`, `P7-05`)

Every activation or refresh returns a signed **Entitlement Envelope** serialized as UTF-8 JSON.

### 4.1 Envelope Structure

```json
{
  "alg": "Ed25519",
  "kid": "fmx-sign-2026-q4",
  "payload": "<base64url-no-pad encoded UTF-8 JSON of EntitlementPayload>",
  "sig": "<base64url-no-pad encoded 64-byte Ed25519 signature>"
}
```

### 4.2 Signature Input (Domain Separation)

The Ed25519 signature is computed over the exact bytes:

```text
"firemex-entitlement-v1\n" || <raw decoded payload JSON bytes>
```

- Verifiers **must** verify the signature over the exact decoded `payload` bytes before trusting any JSON field.
- Verifiers **must** reject any envelope where:
  - Total envelope size exceeds `16,384` bytes (`16 KiB`).
  - `alg` is not literally `"Ed25519"`.
  - `kid` is unknown or retired in the local trusted public-key ring.
  - `sig` is not exactly 64 bytes after base64url decoding.

### 4.3 Entitlement Payload Schema (`schema_version = 1`)

```json
{
  "schema_version": 1,
  "product": "firemex",
  "audience": "firemex-local",
  "entitlement_id": "ent_01J...",
  "revision": 4,
  "license_id": "lic_01J...",
  "customer_id": "cus_01J...",
  "installation_id": "inst_01J...",
  "plan_code": "factory",
  "status": "active",
  "limits": {
    "max_cameras": 24,
    "max_installations": 1
  },
  "issued_at": "2026-12-13T10:00:00Z",
  "not_before": "2026-12-13T10:00:00Z",
  "expires_at": "2027-01-13T10:00:00Z",
  "offline_valid_until": "2026-12-27T10:00:00Z",
  "grace_until": "2027-01-20T10:00:00Z",
  "revoked_at": null,
  "revoked_reason": ""
}
```

### 4.4 Mandatory Verification Checks

1. **Signature & key ID:** Valid Ed25519 signature under a trusted non-revoked `kid`.
2. **Schema & identity:** `schema_version == 1`, `product == "firemex"`, `audience == "firemex-local"`.
3. **Installation binding:** `installation_id` equals this site's persisted local `installation_id` (constant-time comparison).
4. **Limits sanity:** `limits.max_cameras >= 1` and `limits.max_installations >= 1`.
5. **Monotonic revision (anti-replay):** For the same `license_id`, reject incoming entitlements whose `revision` is lower than the last accepted entitlement's `revision`.
6. **UTC time bounds:**
   - All timestamps are RFC 3339 UTC.
   - Reject if `issued_at > expires_at` or `not_before > expires_at`.
   - Allow up to **15 minutes** clock skew for `not_before` to accommodate ordinary NTP drift.
   - Track a monotonic local high-water mark (`last_observed_utc`). Ordinary small backward NTP corrections ($\le 15$ minutes) are tolerated without revoking monitoring; larger backward jumps are logged as a `clock_skew_warning` and trigger an immediate online refresh attempt without silently hiding status.

---

## 5. License State Machine & Safety Rules (`P7-06`, `P7-08`)

Monitoring must **never** silently stop or falsely display healthy coverage. Historical incidents, open alerts, operator logins, and activation/support pages **remain accessible in every state**.

| State | Entry Condition | Visible UI Behavior | Monitoring Worker Rule |
|---|---|---|---|
| `unactivated` | No verified entitlement on disk. | Setup/Activation prompt; clearly indicates AI monitoring is inactive. | Paid AI detection paused (unless a separately signed `pilot` entitlement is installed). |
| `active` | Valid signature, `status == "active"`, `now <= expires_at`, and `now <= offline_valid_until`. | Displays plan name, camera usage (`used / max`), next refresh, and expiry date. | Full AI monitoring allowed up to `limits.max_cameras`. |
| `offline_grace` | Cloud unreachable during refresh, **and** `now <= offline_valid_until` and `now <= expires_at`. | Amber banner showing cloud connectivity issue and exact remaining offline allowance deadline. | Local AI monitoring **continues normally** within licensed limits. |
| `renewal_grace` | Subscription past `expires_at` (or payment failed / `past_due`), **and** `now <= grace_until` and `now <= offline_valid_until`. | Prominent warning banner with reason, grace deadline, and renewal link. | Local AI monitoring continues under published grace policy until `grace_until`. |
| `expired` | `now > grace_until` (or `now > offline_valid_until` without successful refresh). | Urgent system banner explaining monitoring is paused due to expired license or offline deadline exceeded. Open incidents stay reviewable. | AI detection worker stops scheduling new camera analyses; does **not** erase or auto-resolve open incidents. |
| `revoked` | Signed cloud entitlement received with `status == "revoked"` (e.g., chargeback, abuse, admin revocation, or site transfer). | Urgent system banner with revocation notice and support/re-activation guidance. | AI detection worker stops immediately on receipt of authoritative signed revocation. |
| `invalid` | Signature fails, wrong `installation_id`, corrupted local file, or unsupported schema/key. | Clear error banner explaining verification failure (never leaking raw payload internals). | Do not activate or run AI detection. |

### 5.1 Refresh Cadence & Backoff

- **Normal refresh interval:** Every **6 hours** with $\pm 15\%$ randomized jitter to avoid synchronized load spikes.
- **Transient network failure:** Exponential backoff (`1m → 5m → 15m → 1h` cap) while remaining in `offline_grace` until `offline_valid_until`.
- **Authoritative cloud response vs. network error:** Only a signed cloud response (or HTTP `403` with signed revocation payload) transitions a live installation to `revoked`. HTTP `5xx`, DNS failures, timeouts, or TLS errors are treated strictly as transient connectivity outages.

---

## 6. Installation Identity, Reinstall & Transfer Policy (`P7-04`)

- On first boot, the local backend generates a random `installation_id` (`inst_<uuidv4>`) and persists it atomically inside `FIREMEX_DATA_DIR/.firemex_installation_id` (mode `0600`).
- **Backup & Restore:** Restoring a site backup onto replacement hardware restores `installation_id` and cached entitlement; the next online refresh continues seamlessly.
- **Hardware Replacement / Transfer:**
  - **Self-service deactivation (online):** Site admin clicks **Deactivate Installation** in FiremeX or removes the installation from the Customer Portal. Cloud marks that installation `deactivated`, freeing its slot atomically so a new installation can activate with the same license key.
  - **Lost / Destroyed Hardware:** Customer revokes the lost `installation_id` in the Customer Portal (audited in `license_audit_events`) and activates the replacement site.
- **Cloned Filesystem Mitigation:** Because a customer-controlled machine cannot be made completely tamper-proof, periodic refreshes record the installation's request timestamp and optional installation public-key proof so simultaneous conflicting refreshes from cloned machines can be flagged for support review.

---

## 7. Signing Key Rotation Runbook (`P7-09`)

1. **Key ring support:** Local FiremeX ships with a map of trusted `kid -> Ed25519PublicKey` (not a single hardcoded key).
2. **Planned rotation (zero downtime):**
   - Step 1: Generate new Ed25519 key pair (`kid = fmx-sign-YYYY-qN`) in cloud secret storage; register public key as `pending_verify` in `signing_keys`.
   - Step 2: Ship a FiremeX release containing both the current and new public keys.
   - Step 3: Promote the new key to `active` in the cloud issuer so all new activations and 6-hour refreshes receive entitlements signed with the new `kid`.
   - Step 4: After all supported installations have rotated past the maximum offline window (`>= 30 days`), mark the old key `retired`.
3. **Emergency compromise rotation:**
   - Immediately revoke the compromised `kid` in cloud `signing_keys`, activate the standby key, publish an urgent FiremeX update removing the compromised public key, and force refresh for all online installations.

---

## 8. Versioned API Contracts (Week 2 & Week 3 Reference)

### 8.1 Cloud Licensing API (`cloud/`)

| Endpoint | Auth | Request | Response |
|---|---|---|---|
| `POST /v1/licenses/activate` | Activation key (rate-limited) | `{ activation_key, installation_id, installation_label, app_version }` | `{ envelope, refresh_after_seconds }` |
| `POST /v1/licenses/refresh` | Current signed envelope + `installation_id` | `{ installation_id, license_id, current_revision, app_version }` | `{ envelope, refresh_after_seconds }` |
| `POST /v1/licenses/deactivate` | Current signed envelope or Customer Portal session | `{ installation_id, license_id, reason }` | `{ deactivated: true, deactivated_at }` |
| `GET /v1/keys/public` | Public (cacheable) | — | `{ keys: [{ kid, alg, public_key, status, created_at }] }` |

### 8.2 Local FiremeX License API (`backend/`)

| Endpoint | Role | Behavior |
|---|---|---|
| `GET /api/license` | Authenticated (Admin + Operator) | Returns sanitized license status, plan name, camera usage vs. limit, offline deadline, last refresh time. Never exposes raw activation key or signature internals. |
| `POST /api/license/activate` | Admin only (rate-limited) | Accepts `{ activation_key, installation_label }`, calls Cloud `/v1/licenses/activate`, verifies Ed25519 signature locally, persists atomically, returns updated status. |
| `POST /api/license/refresh` | Admin only (rate-limited) | Forces immediate online refresh with Cloud `/v1/licenses/refresh` and updates cached entitlement. |
| `POST /api/license/deactivate` | Admin only | Requests cloud deactivation and clears local active entitlement cleanly. |
