# FiremeX Billing & Payment Operations Baseline

> **Scope:** Week 1 commercial & payment architecture baseline (`P8-01`). Records payment provider evaluation criteria, provider-agnostic adapter boundaries, subscription-to-license transition rules, and open legal/commercial decisions to settle before live billing.

---

## 1. Payment Provider Evaluation (`P8-01`)

Because FiremeX targets organizations locally (including Sri Lanka) and internationally, the billing backend must **not** hard-code vendor-specific payloads into licensing logic. Instead, payment handling sits behind a small internal `BillingProvider` interface in `cloud/internal/billing/`.

| Provider | Merchant of Record (Tax/VAT) | Recurring Subscriptions | Webhooks & Signature Verification | Regional / Merchant Fit | Trade-offs |
|---|---|---|---|---|---|
| **Paddle** | Yes (handles global VAT/sales tax & compliance) | Native hosted checkout + customer portal | Signed webhooks (`Paddle-Signature`) | Strong fit for international B2B SaaS sold from countries without direct Stripe availability | Higher per-transaction fee than raw gateways; payout onboarding review required |
| **Lemon Squeezy** | Yes (handles global VAT/sales tax) | Native subscriptions + built-in license concepts (FiremeX still issues its own Ed25519 entitlements) | HMAC-SHA256 webhook signatures | Fast setup for international SaaS | Less customizable B2B invoicing than Paddle/Stripe |
| **Stripe** | Optional (Stripe Tax is separate; not full MoR) | Industry-standard Checkout, Billing Portal, invoicing & dunning | Ed25519 / HMAC webhook signatures | Best developer tooling where direct merchant entity is supported | Requires direct merchant entity in a Stripe-supported country (e.g., US/UK/SG entity) |
| **PayHere** | No (local payment gateway) | Recurring billing API supported | MD5/hash callback notification | Strong fit for **LKR** domestic Sri Lankan B2B customers | Regional focus; separate global provider needed for international USD/EUR sales |

### Recommended Implementation Strategy for Phases 7–8

1. **Development & Sandbox (Weeks 5–7):** Implement the provider-agnostic `BillingProvider` interface with:
   - A **Mock/Sandbox provider** for deterministic automated tests and local E2E verification.
   - A primary global MoR adapter (**Paddle** or **Stripe**, depending on confirmed merchant entity onboarding) so checkout pages are provider-hosted and FiremeX **never stores card details**.
2. **Regional Extension (Optional):** Add a **PayHere** adapter later if domestic LKR invoicing is required without changing license issuance or local FiremeX code.

---

## 2. Subscription-to-License State Transitions (`P8-05`, `P8-06`)

Payment webhooks are the **only** authoritative trigger for paid entitlement changes. Browser redirect success pages are strictly UX confirmations and never provision licenses on their own.

| Billing Event | Subscription Status | License & Entitlement Consequence |
|---|---|---|
| `checkout.completed` / `subscription.created` (paid) | `active` | Create license (if new), generate one-time activation key (store hash only), set `expires_at = current_period_end`, increment `entitlement_revision`. |
| `invoice.paid` / `subscription.renewed` | `active` | Advance `expires_at = new_period_end`, clear any past-due grace state, increment `entitlement_revision`. Next local 6h refresh picks up the renewed entitlement automatically. |
| `invoice.payment_failed` | `past_due` | Enter `renewal_grace` (`grace_until = expires_at + plan.renewal_grace_hours`). Notify customer by email; keep local site running until `grace_until`. |
| `subscription.updated` (upgrade) | `active` | Apply new plan's `max_cameras` / `max_installations` immediately (prorated via provider), increment `entitlement_revision`. |
| `subscription.updated` (downgrade) | `active` | Schedule limit reduction for next billing period end (recommended default) so active site coverage is not abruptly disrupted; if applied immediately, local admin UI prompts camera selection per `license-lifecycle.md §2.1`. |
| `subscription.canceled` (`cancel_at_period_end = true`) | `canceling` | Keep license `active` until `current_period_end`; then transition to `expired`. |
| `subscription.canceled` (immediate) | `canceled` | Set `expires_at = now` (or grace policy if specified), increment `entitlement_revision`. |
| `charge.refunded` / `charge.disputed` (full refund or fraud) | `revoked` | Mark license `revoked`, record `revoked_at` and `revoked_reason`, increment `entitlement_revision`. Authoritative revocation propagates on next refresh. |

---

## 3. Webhook Safety & Idempotency Rules (`P8-05`)

Every webhook handler in `cloud/internal/billing/` must enforce:

1. **Signature verification first:** Reject unsigned or tampered webhooks with `401 Unauthorized` before touching the database.
2. **Idempotent event ledger:** Persist `(provider, provider_event_id)` in a `billing_webhook_events` table with a `UNIQUE` constraint inside the same transaction as the state update. Duplicate deliveries return `200 OK` without double-issuing keys or bumping revisions.
3. **Out-of-order protection:** Compare `provider_event_timestamp` and current `subscription.current_period_end`. Never downgrade or revoke an active renewed subscription because a stale earlier `payment_failed` or `canceled` webhook arrived late.
4. **Periodic reconciliation:** A scheduled background reconciliation job queries the payment provider for active/past-due subscriptions so missed webhooks are eventually healed.

---

## 4. Open Decisions Required Before Live Commercial Launch

Do **not** infer these from source code; confirm with the project owner and qualified legal/accounting advisors before accepting real payments:

- [ ] **Selling legal entity & country:** Confirms whether Paddle, Lemon Squeezy, Stripe, and/or PayHere is eligible for merchant onboarding.
- [ ] **Pricing & currency matrix:** Monthly vs. annual billing discounts, trial length, and refund window.
- [ ] **Tax, invoicing & privacy compliance:** VAT/GST handling, B2B invoice fields, privacy policy, and data retention window for cloud customer records.
- [ ] **ML commercial distribution rights:** Resolve Ultralytics YOLOv8 **AGPL-3.0** obligations (Ultralytics Enterprise License or switch to an Apache-2.0/MIT-licensed detector/runtime) prior to commercial sale.
