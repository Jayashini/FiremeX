-- FiremeX Cloud Licensing & Customer Schema (Phase 7 / Week 1)
-- Migration: 0001_customers_and_licenses.sql
--
-- Security boundaries:
--   1. This database is strictly separate from any customer's local FiremeX
--      surveillance database. No camera frames, snapshots, or local operator
--      accounts are stored here.
--   2. Activation keys are stored only as domain-separated SHA-256 hashes plus
--      a short redacted prefix (key_prefix). Plaintext keys are never persisted.
--   3. Ed25519 signing private keys are NEVER stored in PostgreSQL; signing_keys
--      stores public verification metadata only.

BEGIN;

-- ---------------------------------------------------------------------------
-- 1. Commercial Plans (server-controlled entitlements)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS plans (
    code                  TEXT        PRIMARY KEY,
    name                  TEXT        NOT NULL,
    description           TEXT        NOT NULL DEFAULT '',
    max_cameras           INTEGER     NOT NULL CHECK (max_cameras >= 1),
    max_installations     INTEGER     NOT NULL CHECK (max_installations >= 1),
    offline_grace_hours   INTEGER     NOT NULL CHECK (offline_grace_hours >= 0),
    renewal_grace_hours   INTEGER     NOT NULL CHECK (renewal_grace_hours >= 0),
    billing_interval      TEXT        NOT NULL CHECK (billing_interval IN ('none', 'monthly', 'annual')),
    price_cents           INTEGER     NOT NULL DEFAULT 0 CHECK (price_cents >= 0),
    currency              TEXT        NOT NULL DEFAULT 'USD' CHECK (char_length(currency) = 3),
    is_public             BOOLEAN     NOT NULL DEFAULT FALSE,
    is_active             BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO plans (
    code, name, description, max_cameras, max_installations,
    offline_grace_hours, renewal_grace_hours, billing_interval,
    price_cents, currency, is_public, is_active
) VALUES
    ('pilot',      'Pilot / Trial',      'Signed time-boxed pilot license for evaluation sites.',          4,  1,  72,   0, 'none',    0, 'USD', FALSE, TRUE),
    ('starter',    'Starter Site',       'Single small site with up to 8 AI-monitored cameras.',           8,  1, 168,  72, 'monthly', 0, 'USD', TRUE,  TRUE),
    ('factory',    'Factory Operations', 'Standard factory or warehouse up to 24 AI-monitored cameras.',  24,  1, 336, 168, 'monthly', 0, 'USD', TRUE,  TRUE),
    ('enterprise', 'Enterprise Site',    'Large facility with up to 64 AI-monitored cameras and 3 sites.', 64, 3, 336, 168, 'annual',  0, 'USD', TRUE,  TRUE)
ON CONFLICT (code) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 2. Cloud Customers (separate from local site operators)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS customers (
    id                 TEXT        PRIMARY KEY,
    email              TEXT        NOT NULL,
    password_hash      TEXT        NOT NULL DEFAULT '',
    company_name       TEXT        NOT NULL,
    country_code       TEXT        NOT NULL DEFAULT '',
    status             TEXT        NOT NULL DEFAULT 'active'
                                   CHECK (status IN ('pending_verification', 'active', 'suspended', 'deleted')),
    email_verified_at  TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT customers_email_lowercase CHECK (email = lower(email))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_customers_email_unique
    ON customers (email)
    WHERE status <> 'deleted';

-- ---------------------------------------------------------------------------
-- 3. Subscriptions (provider-agnostic billing record)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS subscriptions (
    id                        TEXT        PRIMARY KEY,
    customer_id               TEXT        NOT NULL REFERENCES customers(id) ON DELETE RESTRICT,
    plan_code                 TEXT        NOT NULL REFERENCES plans(code)   ON DELETE RESTRICT,
    provider                  TEXT        NOT NULL CHECK (provider IN ('manual', 'sandbox', 'paddle', 'lemonsqueezy', 'stripe', 'payhere')),
    provider_customer_id      TEXT        NOT NULL DEFAULT '',
    provider_subscription_id  TEXT,
    status                    TEXT        NOT NULL
                                          CHECK (status IN ('incomplete', 'trialing', 'active', 'past_due', 'canceling', 'canceled', 'revoked')),
    current_period_start      TIMESTAMPTZ NOT NULL,
    current_period_end        TIMESTAMPTZ NOT NULL,
    cancel_at_period_end      BOOLEAN     NOT NULL DEFAULT FALSE,
    canceled_at               TIMESTAMPTZ,
    last_provider_event_at    TIMESTAMPTZ,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT subscriptions_period_order CHECK (current_period_end >= current_period_start)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_subscriptions_provider_sub_unique
    ON subscriptions (provider, provider_subscription_id)
    WHERE provider_subscription_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_subscriptions_customer_id
    ON subscriptions (customer_id);

-- ---------------------------------------------------------------------------
-- 4. Commercial Licenses (activation key hash + entitlement bounds)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS licenses (
    id                    TEXT        PRIMARY KEY,
    customer_id           TEXT        NOT NULL REFERENCES customers(id)     ON DELETE RESTRICT,
    subscription_id       TEXT                 REFERENCES subscriptions(id) ON DELETE RESTRICT,
    plan_code             TEXT        NOT NULL REFERENCES plans(code)       ON DELETE RESTRICT,
    key_prefix            TEXT        NOT NULL,
    key_hash              TEXT        NOT NULL UNIQUE,
    status                TEXT        NOT NULL DEFAULT 'active'
                                      CHECK (status IN ('active', 'renewal_grace', 'expired', 'revoked')),
    max_cameras           INTEGER     NOT NULL CHECK (max_cameras >= 1),
    max_installations     INTEGER     NOT NULL CHECK (max_installations >= 1),
    offline_grace_hours   INTEGER     NOT NULL CHECK (offline_grace_hours >= 0),
    renewal_grace_hours   INTEGER     NOT NULL CHECK (renewal_grace_hours >= 0),
    entitlement_revision  BIGINT      NOT NULL DEFAULT 1 CHECK (entitlement_revision >= 1),
    issued_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at            TIMESTAMPTZ NOT NULL,
    grace_until           TIMESTAMPTZ NOT NULL,
    revoked_at            TIMESTAMPTZ,
    revoked_reason        TEXT        NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT licenses_grace_order CHECK (grace_until >= expires_at),
    CONSTRAINT licenses_revoked_consistency CHECK (
        (status = 'revoked' AND revoked_at IS NOT NULL)
        OR (status <> 'revoked' AND revoked_at IS NULL)
    )
);

CREATE INDEX IF NOT EXISTS idx_licenses_customer_id
    ON licenses (customer_id);

CREATE INDEX IF NOT EXISTS idx_licenses_subscription_id
    ON licenses (subscription_id)
    WHERE subscription_id IS NOT NULL;

-- ---------------------------------------------------------------------------
-- 5. Bound Local Installations
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS installations (
    id                         TEXT        PRIMARY KEY,
    license_id                 TEXT        NOT NULL REFERENCES licenses(id) ON DELETE RESTRICT,
    installation_id            TEXT        NOT NULL,
    installation_public_key    TEXT        NOT NULL DEFAULT '',
    label                      TEXT        NOT NULL DEFAULT '',
    app_version                TEXT        NOT NULL DEFAULT '',
    status                     TEXT        NOT NULL DEFAULT 'active'
                                           CHECK (status IN ('active', 'deactivated', 'revoked')),
    last_entitlement_revision  BIGINT      NOT NULL DEFAULT 1 CHECK (last_entitlement_revision >= 1),
    activated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_refreshed_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deactivated_at             TIMESTAMPTZ,
    deactivation_reason        TEXT        NOT NULL DEFAULT '',
    created_at                 TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                 TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT installations_deactivated_consistency CHECK (
        (status = 'active' AND deactivated_at IS NULL)
        OR (status <> 'active' AND deactivated_at IS NOT NULL)
    )
);

-- Prevent a single local site from holding two simultaneous active license bindings.
CREATE UNIQUE INDEX IF NOT EXISTS idx_installations_active_site_unique
    ON installations (installation_id)
    WHERE status = 'active';

-- Fast count & lookup of active slots consumed against a license.
CREATE INDEX IF NOT EXISTS idx_installations_license_active
    ON installations (license_id)
    WHERE status = 'active';

-- ---------------------------------------------------------------------------
-- 6. Ed25519 Signing Key Public Registry (for zero-downtime key rotation)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS signing_keys (
    kid             TEXT        PRIMARY KEY,
    algorithm       TEXT        NOT NULL DEFAULT 'Ed25519' CHECK (algorithm = 'Ed25519'),
    public_key_b64  TEXT        NOT NULL UNIQUE,
    status          TEXT        NOT NULL
                                CHECK (status IN ('pending_verify', 'active', 'retired', 'revoked')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    activated_at    TIMESTAMPTZ,
    retired_at      TIMESTAMPTZ,
    revoked_at      TIMESTAMPTZ
);

-- Enforce at most one active signing key at a time.
CREATE UNIQUE INDEX IF NOT EXISTS idx_signing_keys_single_active
    ON signing_keys (status)
    WHERE status = 'active';

-- ---------------------------------------------------------------------------
-- 7. License Audit Events (append-only; redacted metadata only)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS license_audit_events (
    id               BIGSERIAL   PRIMARY KEY,
    event_type       TEXT        NOT NULL,
    actor_type       TEXT        NOT NULL CHECK (actor_type IN ('system', 'customer', 'installation', 'admin', 'webhook')),
    actor_id         TEXT        NOT NULL DEFAULT '',
    customer_id      TEXT                 REFERENCES customers(id) ON DELETE SET NULL,
    license_id       TEXT                 REFERENCES licenses(id)  ON DELETE SET NULL,
    installation_id  TEXT        NOT NULL DEFAULT '',
    key_prefix       TEXT        NOT NULL DEFAULT '',
    remote_ip        TEXT        NOT NULL DEFAULT '',
    outcome          TEXT        NOT NULL CHECK (outcome IN ('success', 'denied', 'error')),
    reason           TEXT        NOT NULL DEFAULT '',
    metadata_json    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_license_audit_license_time
    ON license_audit_events (license_id, created_at DESC)
    WHERE license_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_license_audit_customer_time
    ON license_audit_events (customer_id, created_at DESC)
    WHERE customer_id IS NOT NULL;

COMMIT;
