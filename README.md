# Xego

Xego is a Nigeria-focused merchant checkout experience that uses WhatsApp Cloud API and Telegram Bot API as customer interfaces, hosted card checkout, and a bank-transfer payment path. Bank-transfer payments are completed on the Interswitch checkout like cards, and Xego verifies the result before marking the payment successful. It does not store card data in chat.
It also supports a mobile data purchase flow for MTN, Airtel, Glo, and 9mobile fulfilled through VTPass (or the Interswitch Quickteller VTU rail).

## Architecture

```text
Customer WhatsApp / Telegram
       | signed webhooks
       v
app/ (HTTP handlers, admin panel)
   |
   |- service/ (conversation state machine, refunds, settlements, invoices, KYC, data)
   |      |
   |      |- providers/payout/  (bank transfer rails)
   |      `- providers/refund/  (refund rails)
   |
   `- store/ (PostgreSQL: payments, sessions, audit, KYC, thrift, invoices, data)
              |- durable webhook/inbound queues
              |- transactional message outbox
              `- idempotent payout outbox
```

Payment success is written only after the backend calls provider verification and confirms the reference, amount, currency, channel, and available payment/merchant metadata. Both card and bank-transfer payments are routed through the Interswitch gateway (hosted checkout, server-side requery verification).

## Local development

Requirements:

- Go 1.26.x
- PostgreSQL 15 or newer

Copy `.env.example` to `.env`, provide a local `DATABASE_URL`, then load the variables into your shell. The template boots in `APP_ENV=development`; the identity and screening providers are live integrations, so fill `NINBVNPORTAL_API_KEY` and `SCREENING_API_BASE` (plus the Interswitch sandbox credentials) before the server will start. Generate the admin bcrypt hash interactively:

```powershell
go run ./cmd/demo hash-password
```

In the Docker Compose `.env` file, keep the bcrypt hash inside single quotes so its `$` characters remain literal.

Run the service:

```powershell
go run ./cmd/demo migrate
go run ./cmd/demo seed
go run ./cmd/demo server
```

Useful commands:

```powershell
go test ./...
go vet ./...
go run ./cmd/demo reconcile
go run ./cmd/demo reconcile3
go run ./cmd/demo settle <merchant-id> <batch-no>
go run ./cmd/demo refund <merchant-id> <payment-reference>
go run ./cmd/demo retain
```

## Oracle Free Tier deployment

1. Reserve the VM's public IPv4 address.
2. Create the hostname by replacing dots with hyphens: `203.0.113.10` becomes `203-0-113-10.sslip.io`.
3. In the Oracle VCN security list and the VM firewall, allow inbound TCP 80/443 and UDP 443.
4. Install Docker Engine and the Compose plugin on the VPS, or deploy the native systemd binary if using the existing non-Docker setup.
5. Copy the repository and create `.env` from `.env.example`.
6. Set `PUBLIC_HOST` to the sslip.io hostname and `BASE_URL` to its HTTPS URL.
7. Start or restart the service.

Caddy obtains and renews TLS automatically. If the reserved public IP or hostname changes, update `PUBLIC_HOST`, `BASE_URL`, Meta's callback URL, Telegram's webhook URL, Interswitch's webhook URL, and the approved WhatsApp template link policy as applicable.

Back up PostgreSQL before upgrades. Keep the database port private; only Caddy exposes public ports.

### Native VPS rebuild script

For the existing non-Docker Ubuntu VPS setup, rebuild and restart from the checked-out repo with:

```bash
cd /tmp/whatsapp-payment-build
bash deploy/rebuild-vps.sh
```

The script pulls latest code, downloads Go modules, runs tests and `go vet`, builds the binary, installs it to `/opt/whatsapp-payment/whatsapp-payment-demo`, runs migrations using `/etc/whatsapp-payment.env`, restarts `whatsapp-payment`, and prints recent logs. To skip slower checks during a quick demo rebuild:

```bash
RUN_TESTS=0 RUN_VET=0 bash deploy/rebuild-vps.sh
```

## Provider setup

### Merchant registration email confirmation

Standard user onboarding collects an email for checkout and receipts and verifies it with a 6-digit confirmation code — on every track. In the browser flow the code step is a dedicated page; on the chat FSM the emailed code is entered in chat (wrong codes get a friendly re-ask, `RESEND` issues a fresh code, `CHANGE EMAIL` restarts the step, and five wrong entries lock the attempt). For manual demos without SMTP, `EMAIL_DEMO_CODE_IN_CHAT=true` surfaces the code in the chat transcript instead. The same code gate also protects **Register merchant**, a higher-trust action.

**Aggregated chat collection.** Chat flows never ask one field per message: onboarding takes the name and email together (or either alone — the missing half is asked next), the Tier-1 details block takes DOB + gender + address in one message, and merchant registration takes business name + category + description in one message. Labeled lines (`Name: ...`, `DOB: ...`) or a plain line per fact both parse; a partial or garbled message is re-asked naming exactly what is missing while echoing what was captured — nothing retyped, nothing discarded. The same pattern covers the individual KYC upgrade (details block, photo ID type + number, BVN + NIN, EDD set) and the existing thrift/invoice concat forms. A `go/ast` guard (`internal/service/chat_states_guard_test.go`) fails the build if any dispatched chat state collects free-text facts without either aggregating or an explicit exemption (verification codes, amounts, selections, confirms, one atomic fact), and equally if a classified state disappears from the dispatcher — the manifests cannot drift into fiction.

Merchant requests start as `awaiting_approval`. An admin must approve the request in `/admin/merchants`; approval creates the payable merchant record, links the requesting user as the merchant owner, and unlocks merchant-only invoice features.

For real email delivery, configure:

```env
EMAIL_CONFIRMATION_ENABLED=true
SMTP_HOST=smtp.example.com
SMTP_PORT=587
SMTP_USERNAME=replace-me
SMTP_PASSWORD=replace-me
SMTP_FROM=hello@example.com
```

To deliver through **Infobip**, set `SMTP_PROVIDER=infobip`. The relay endpoint defaults to `smtp-api.infobip.com` on port 587 (STARTTLS), so only credentials and a verified sender are needed:

```env
SMTP_PROVIDER=infobip
# Your Infobip account username, or App when SMTP_PASSWORD holds an API key.
SMTP_USERNAME=App
SMTP_PASSWORD=replace-with-api-key
SMTP_FROM=hello@your-verified-domain.com
```

Infobip authenticates with either your account username and password or `App` paired with an API key, over PLAIN or LOGIN; the sender uses PLAIN, which Infobip supports. Port 465 uses implicit TLS instead of STARTTLS, and a server that does not offer TLS is refused on any port. `SMTP_HOST` overrides the default endpoint when your account lives in another region: `smtp-api-gb1.infobip.com` (Great Britain), `smtp-api-us.infobip.com` (US), `smtp-api-mum.infobip.com` (Mumbai), `smtp-api-id.infobip.com` (Indonesia), or `smtp-api-eu.infobip.com` for Schrems II data residency, all on 587 or 465; `smtp-api-ae2.infobip.com` (MENA), `smtp-api-pk2.infobip.com` (Pakistan), `smtp-api-qa1.infobip.com` (Qatar), `smtp-api-sa3.infobip.com` (Saudi Arabia) and `smtp-api-tr1.infobip.com` (Türkiye) accept 587 only. The `From` domain must be registered and verified in the Infobip account before mail is accepted for delivery, and only addresses given in `RCPT` receive the message. A missing username or password fails startup rather than the first sign-in code.

For a local or investor-demo rehearsal before SMTP is ready, set `EMAIL_DEMO_CODE_IN_CHAT=true`. Do not use the chat fallback for production-like testing because it proves the flow, not email ownership. The service refuses to start with `EMAIL_DEMO_CODE_IN_CHAT=true` when `APP_ENV=production`.

### Two-factor authentication (admin & merchant login)

Admin and merchant sign-in supports three second factors, managed per account from `/admin/security` and `/merchant/security`:

- **Authenticator app (TOTP)** — password first, then a 6-digit code. Enrollment shows a QR code and a manual secret; the shared secret is stored AES-256-GCM encrypted (never in plaintext).
- **Emailed one-time codes** — a 6-digit code is sent to the account's address at each sign-in. Needs SMTP configured.
- **Passkeys (WebAuthn)** — fingerprint, face unlock, or a security key on the device. Enabled when `BASE_URL` is a browsable origin; several passkeys can be registered per account.

A sign-in that has enrolled a factor always steps up after the password, even when `TOTP_ENABLED=false` (the flag only makes the second step mandatory for accounts that have not enrolled anything — such accounts enroll an authenticator on first sign-in). A mistyped code keeps the step alive for a bounded number of retries instead of forcing a fresh sign-in. An operator can reset a merchant's factors from `/admin/merchants` when a device is lost.

```env
TOTP_ENABLED=true
TOTP_ENCRYPTION_KEY=replace-with-64-hex-chars-32-bytes
```

`TOTP_ENABLED` defaults to on in production. `TOTP_ENCRYPTION_KEY` is a 32-byte key as 64 hex characters; generate one with `go run ./cmd/demo random-totp-key`. Production refuses to start with TOTP enabled but no valid key.

### Admin console roles (RBAC)

The admin console uses named accounts with roles instead of a single fixed admin. `ADMIN_EMAIL` / `ADMIN_PASSWORD_HASH` bootstrap the primary `admin` account on `migrate` (and are re-synced at server start), and additional operators are managed at `/admin/admins`:

- **admin** — full console control (payment terms, thrift payouts, scanning config, webhooks, MFA reset, operator management)
- **compliance** — read dashboards + approve merchant registrations
- **support** — read dashboards + reset merchant passwords
- **readonly** — view dashboards only

Role checks are enforced by middleware on every admin route; disabled accounts are rejected at session validation.

### Rate limiting

Public and webhook endpoints are rate limited per client IP with fixed one-minute windows:

- **Webhooks** (`/webhooks/whatsapp`, `/webhooks/telegram`, `/webhooks/instagram`, `/webhooks/tiktok`, `/webhooks/sms`, `/webhooks/interswitch`, `/webhooks/vtpass`): `RATE_LIMIT_WEBHOOKS_PER_MINUTE` (default 120)
- **Public pages** (`/payments/return`, `/checkout/*`, `/receipts/*`, `/invoices/*`, `/thrift/*`, `/scan/*`, `/link/*`): `RATE_LIMIT_PUBLIC_PER_MINUTE` (default 60)
- **Scanner API** (`/api/readers/scan`): `RATE_LIMIT_SCAN_PER_MINUTE` (default 30)
- **Partner API** (per key, `/api/v1/*`): `RATE_LIMIT_API_KEYS_PER_MINUTE` (default 300)

When `REDIS_URL` is set, counters live in Redis (atomic, shared across replicas, keys expire per window). Without Redis, an in-memory limiter is used per process. If Redis becomes unreachable the limiter fails open and logs the error, so an unavailable cache never blocks payments.

### Audit log

Every privileged action (admin/merchant account changes, merchant approvals and terms, scanning service changes, TOTP enrollment/disable, thrift payouts) is written to `audit_logs` with the actor, IP, action, resource, and details. Rows are **hash-chained** (each row carries the SHA-256 of the previous row) and the database rejects updates and deletes via an append-only trigger, so retroactive edits are detectable. View the trail and its integrity status at `/admin/audit` (admin and compliance roles). If an audit write fails, the action still completes but an error is logged loudly.

### Structured logging & error redaction

Logs are emitted as JSON (`LOG_FORMAT=json`, default) or text (`LOG_FORMAT=text`), at `LOG_LEVEL` (default `info`). Every request gets a correlation ID (`X-Request-ID` header, echoed on responses) and every log record emitted while handling a request carries `request_id`; background workers log without it. Point log rotation at stdout with ~1 year retention.

Provider error strings are sanitized before they are persisted or logged (`internal/redact`): API keys, bearer tokens, long high-entropy strings, card numbers, phone numbers, emails, and credentials embedded in URLs are masked, whitespace collapsed, and text truncated to 500 runes (300 in log records).

### Encryption at rest

Chat payloads (inbound messages and the outbox) and admin/merchant session CSRF tokens are sealed with AES-256-GCM (`internal/crypto`) before they hit the database, so raw message bodies and CSRF secrets never sit on disk in plaintext:

```env
DATA_ENCRYPTION_KEY=replace-with-64-hex-chars-32-bytes
```

`DATA_ENCRYPTION_KEY` is a 32-byte key as 64 hex characters; generate one with `go run ./cmd/demo random-data-key`. Production refuses to start without it; in development (without a key) values pass through unchanged so local iteration stays simple. Run `go run ./cmd/demo migrate` once after setting the key — migration 024 converts the chat payload columns to text and `EncryptLegacyAtRest` re-seals any existing plaintext rows in batches (also runs automatically at server start). Stored values carry an `enc:v1:` version prefix so keys can be rotated without a schema change. Session bearer tokens were already stored only as SHA-256 hashes. Searchable PII such as `users.email` intentionally remains plaintext so lookups keep working — protect those columns with PostgreSQL volume-level encryption at the filesystem layer.

### Retention purge & legal holds

The retention worker (`go run ./cmd/demo retain`, or every 24h at server start) enforces `RETENTION_PERIOD` (default 90 days). Deletes run in bounded batches (keyset `LIMIT 500`) so no table is locked in one giant transaction. Before financial records are hard-deleted they are snapshotted into an append-only **archive ledger** (`archive_ledger`, hash-chained and mutation-rejected like the audit log), so MLPA record keeping survives retention:

- **Payments** (+ their `payment_events`) → archived, then deleted
- **Invoices** (+ items + invoice payments) → archived, then deleted
- **Completed/cancelled thrift groups** (+ members, cycles, contributions, payouts) → archived, then deleted
- **Audit entries** older than the cutoff → archived, then purged; the retained chain is re-rooted so `/admin/audit` still verifies
- Chat/webhook/sms rows, sessions, tokens and registration requests are deleted directly

Legal holds freeze a subject so retention never touches it — for subpoenas, disputes, or investigations. Manage them at `/admin/legal-holds` (admin role). A hold can cover a `user`, `payment`, `invoice`, or `thrift_group`; holds on a user protect all their records. The purge skips anything with an active hold, and `/admin/archive` shows the immutable ledger of archived records. Holds and archive writes are themselves audited.

### Customer identity ladder (KYC)

Customer verification is modeled as a tiered ladder in `internal/kyc` (migration `026_kyc_ladder.sql`, tier set updated in migration `073_individual_three_tiers.sql`). Every user starts at **L0** and advances one adjacent rung at a time, each gated on evidence recorded against the profile. The three customer tiers map onto the CBN tier classification; the old L4 (EDD-only) rung is retired and legacy L2/L3/L4 profiles are demoted to L1 (migration 073) to re-verify under the new evidence:

| Tier | CBN tier | Requirement |
|------|----------|-------------|
| L0 | — | Unverified (default) |
| L1 | CBN Tier 1 | Channel confirmed + self-declared basic details on file (legal name, date of birth, gender, residential address) |
| L2 | CBN Tier 2 | Government-issued photo ID + both a verified BVN and a verified NIN |
| L3 | CBN Tier 3 | Residential address proof + enhanced due diligence (EDD) |

The ladder is enforced in the store (`AdvanceKYCTier`/`AdvanceKYCTierTo`/`DowngradeKYCTier`): advances must be adjacent with the matching evidence, downgrades can drop to any lower tier, and a sanctions/PEP screening decision of `strong`/`blocked` halts advancement until cleared (`clear`/`manually_cleared`). Every transition, screening, and manual review is written to the audit log (`kyc.tier_advanced`, `kyc.tier_downgraded`, `kyc.review_approved`, `kyc.review_rejected`, `kyc.screening_recorded`).

Sanctions/PEP screening runs through the `SanctionsScreener` port (`internal/ports`). `SCREENING_PROVIDER=http` posts the identity fields to `{SCREENING_API_BASE}/screen` and maps the vendor's `{decision|status, matched_names, reference}` response onto `clear`/`possible`/`strong` — `SCREENING_API_BASE` is required at boot. `SCREENING_PROVIDER=dojah` calls Dojah's `/api/v2/aml/screening` instead, authenticating with the `DOJAH_*` keys; the payment-time lane (spec G2) defaults to a deterministic simulated screener and accepts the same Dojah adapter via `PAYMENT_SCREENING_PROVIDER=dojah`. Every screening row records the vendor list version it ran against (migration 098), and the rescreen worker re-evaluates open-hold payment screenings when that list version moves. Screening runs when the CBN Tier-1 basic-details application is processed (chat or browser upgrade flow) ahead of the L1 promotion, and a background worker re-screens profiles every `KYC_RESCREEN_PERIOD` (default 90 days, `go run ./cmd/demo rescreen` for a manual run); a `strong`/`blocked` rescreen downgrades the profile to L1 and opens a review case.

In the demo flow, the customer completes **CBN Tier 1** by confirming their channel and self-declared basic details (name, DOB, gender, address) — inside chat onboarding or via the browser upgrade flow — and is sanctions/PEP screened as part of the application. A `clear` outcome promotes them to **L1**; a `strong`/`blocked` screening parks the profile and opens a manual review case instead (a clean outcome is required to advance). Reaching **CBN Tier 2** (L2) requires a government-issued photo ID plus **both** a verified BVN and a verified NIN, run through the `IdentityVerifier` port (`internal/ports`) — `IDENTITY_PROVIDER=ninbvnportal` calls the live ninbvnportal.com.ng lookup and `NINBVNPORTAL_API_KEY` is required at boot; other vendors (Smile ID / Youverify / Dojah / Prembly) plug in behind the same interface. The top tier (**CBN Tier 3**, L3) adds a structural residential-address proof and a completed enhanced due diligence (EDD) case. L2 is the approved/money-out tier that unlocks thrift and individual pay. Compliance teams manage the ladder and the manual review queue at `/admin/kyc` (admin/compliance roles): tier distribution, screening outcomes, and approve/reject actions on `pending` cases.

ML/FT risk scoring (`internal/kyc.ScoreRisk`) aggregates scored risk observations (the `risk_events` table) with the tier and last screening decision into a 0-100 score and a `low`/`medium`/`high` band (CBN risk-based approach): unverified identities and strong/possible sanctions matches add weight, completed EDD subtracts it, and the band persists on the KYC profile (`risk_band`/`risk_score`). Any `RecordRiskEvent` call recomputes the band transactionally and audits `kyc.risk_scored`; the rescreen worker and `go run ./cmd/demo recompute-risk` refresh it too. The band is shown on the `/admin/kyc` profiles table.

Two rules stop that score from ratcheting. **Age:** an observation's weight decays geometrically under `RISK_DECAY_HALF_LIFE` (default 90 days — the same clock the rescreen worker runs on), so a suspicion fades unless it is renewed; `0` disables decay and keeps the historic full-weight-forever behaviour, which is a change an operator makes deliberately. **Correction:** resolving an alert as a false positive — the default disposition when a `resolved` alert closes without escalation — appends a negative observation (`monitor_<rule>_cleared`) that cancels the weight the alert added. The cancellation is dated with the observation it corrects and carries the originating alert id, so the pair cancels exactly under any half-life, a re-resolve records no second cancellation, and the risk event cannot be attributed to the wrong alert. An escalated (confirmed) alert keeps its weight. The recompute's audit row records the half-life the score was computed under, so a band change is explainable after the knob is tuned.

Transaction monitoring (`internal/kyc.RunTransactionMonitor`) evaluates settled money movements every 15 minutes — across card/transfer payments, wallet top-ups, standing-account bank credits, refunds, and merchant settlement payouts (attributed to the merchant owner) — against behaviour rules — velocity (more than `MONITOR_VELOCITY_LIMIT` movements per `MONITOR_VELOCITY_WINDOW`), structuring (several movements just under a threshold), round amounts, and high-risk counterparty categories (`MONITOR_HIGH_RISK_CATEGORIES`) — and records each finding in `transaction_alerts` tagged with the rails it fired over and a dedupe reference, so a rescan or redelivery never duplicates an alert. A settled standing-account bank credit is monitored as the webhook applies it; payments are monitored by both the event consumer and the periodic scan. Medium/high alerts open a `monitoring` manual review case and feed the ML/FT risk score; the compliance queue at `/admin/kyc` shows every alert with Ack/Escalate/Resolve actions. `go run ./cmd/demo monitor` runs a manual pass.

**Fraud lane (distinct from AML).** Fraud signals are scored by their own engine (`internal/fraud`), not the AML monitor, so payment/payout fraud is triaged on its own queue and never silently becomes an AML alert. A 15-minute sweep (`MonitorFraud`, `go run ./cmd/demo fraud-monitor`) evaluates failed-attempt bursts, payment/dispute/refund/payout velocity, and first-time payout destinations over the payments and payouts rails, filing `lane='fraud'` rows in the same `transaction_alerts` store (migration `092_fraud_lane.sql`), deduped per lane + subject + rule + reference. Medium/high findings open a `fraud` review case at `/admin/fraud`. Rules are configured with `FRAUD_*` knobs (window, per-rule limits, new-destination window and minimum). A fraud alert **never** writes a `risk_events` row, so the ML/FT score stays AML-only.

**Step-up re-authentication (band action).** A merchant payout whose owner is in the high risk band is refused with `ErrStepUpRequired` before any payout row is created unless a fresh second factor was presented. The merchant confirms an authenticator code at `/merchant/payouts/step-up`; a valid TOTP mints a short-lived grant in `step_up_grants` (migration `093_step_up_grants.sql`, `STEP_UP_TTL`) and the payout can then be requested. Controlled by `STEP_UP_ENABLED` (default off) and `STEP_UP_BAND` (default `high`); the settlement worker (`DispatchPending`) deliberately bypasses the gate, so a payout already queued is never stalled by it.

**Trust Fabric network signals.** Two findings from the network layer also move the score, so an identity's band reflects who it moves with and not only what it did on its own. A browser fingerprint used by more than one identity records `network_shared_device` (`kyc.SharedDeviceRisk`: 15 with one co-user, +10 each, capped at 45 — a family laptop is weak evidence and the cap keeps a shared cyber-café machine below one high-severity rule hit). Membership of a ring whose case carries confirmed alert evidence records `network_ring_member` (`kyc.RingMembershipRisk`: 30, +10 per extra confirmation and per member beyond a pair, capped at 70 — reachable only through several confirmed members). Both are recorded symmetrically and once per identity: the one that signs in second is not the only one carrying the link, and the earlier one is backfilled the moment the share becomes knowable.

The two are treated differently on purpose. A shared browser is a **fact**, so nothing cancels it — the family laptop is still a family laptop after a reviewer clears a case — and it ages on the risk-decay clock like every other observation. Ring membership is a **judgement**, so resolving the case as a false positive cancels each member's weight exactly, through the same dated-pair cancellation the monitoring alerts use; a case resolved as confirmed keeps the weight, along with the allowance freeze that goes with it. Ring observations name the ring by an opaque digest rather than the member list, so a customer's own record and data export never enumerate the identities they were linked to. `/admin/network` is the triage view; `trusted_devices` (indexed by fingerprint since migration `079`) is what makes a shared browser knowable at all.

### Merchant KYB: submitted documents, reviewer dispositions

The business ladder (B0–B3) is the KYB twin of the customer ladder, held in `business_kyb_profiles`. B0 → B1 is the corporate hard gate: it needs the full suite — `cac_verified`, `tin_verified`, `ubo_cleared`, `location_verified`, `scuml_submitted` — and past B0 a non-blocked sanctions/PEP decision is required too. Evidence is **not** the tier's requirement list: an evidence key counts only when the merchant submitted the document behind it **and** a reviewer recorded a disposition on that document (`business_kyb_documents.reviews`, migration `078_kyb_document_reviews.sql`). `store.DeriveKYBEvidence` returns the keys the submitted documents justify; `store.VerifiedKYBEvidence` returns the subset a reviewer has verified; `AdvanceKYBTier` refuses a B1 advance unless all five keys are verified. A bare upgrade request therefore can never become a tier, whoever approves it.

Merchants submit in either surface. The browser flow (`WebFlowKYBRequest`, reached from *Request KYB upgrade*) walks Merchant → Corporate → Owners → Location → Compliance → Note → Review, and accepts **uploads** of the CAC certificate, the TIN certificate and a utility bill, OCR'd to text by the AI image reader (the reading, never the raw file, is stored). The Location step asks the browser for permission once and records the position and its accuracy alongside the utility-bill reading — the only check that uses something a merchant cannot simply type. The chat path (`kyb_request_details`) collects the same five items in **one aggregated message**; the reviewer then checks those claims against the register in the console.

Compliance works the documents at `/admin/kyb`: the *Corporate documents* panel shows each submitted document, its reviewer status, and any third-party proposal, with Verify/Reject per document and one-click registry and location checks. Three adapters back those checks, all defaulting to a documented deterministic simulator so the panel always has a proposal to judge:

| Check | Port | Simulator default | Live adapter |
| --- | --- | --- | --- |
| CAC registration | `CorporateRegistryVerifier` | `CAC_PROVIDER=simulated` | `CAC_PROVIDER=http` → `{CAC_API_BASE}/corporate-verification` |
| FIRS TIN | `TaxIDVerifier` | `FIRS_PROVIDER=simulated` | `FIRS_PROVIDER=http` → `{FIRS_API_BASE}/tin-verification` |
| Operating address | `LocationVerifier` | `LOCATION_PROVIDER=simulated` | `LOCATION_PROVIDER=http` → `{LOCATION_API_BASE}/location-verification` (`LOCATION_MAX_DISTANCE_M`, default 5000) |

A proposal never verifies anything: it informs the reviewer's disposition, which is the only thing the gate reads. Replacing a submitted document clears the dispositions it carried (a certificate that has since been swapped out is not the one that was reviewed), while an identical resubmission keeps them. Every disposition, registry check and location check is audited (`kyb.document.reviewed`, `admin.kyb.documents.registry_checked`, `admin.kyb.documents.location_checked`).

### Cross-channel identity carry-over

KYC tier is **global** to the customer, not per channel: the surviving primary account's `account_level`, `verification_level`, and KYC profile follow the customer across WhatsApp, Telegram, Instagram, and TikTok. A customer whose global identity already cleared the approved/money-out tier (individual account label with KYC ≥ L2) is therefore never re-hijacked into per-channel onboarding on a fresh channel. When such a user first messages from an un-stamped channel, `Handle` routes to `handleNewChannelForApprovedUser` (`internal/service/conversation_onboarding.go`): they get a one-time, non-blocking intro ("It's the same you — your <channel> is now linked to your Xego account") followed by the menu, and the channel is durably stamped via `MarkChannelOnboarded` (a KYC-neutral `UPDATE` that touches only that channel's `*_confirmed_at` via `COALESCE`, never `verification_level`, `account_level`, or KYC tier). The stamp closes the gate so the intro fires exactly once. Users who have NOT reached an approved global tier still go through per-channel account confirmation exactly as before. Regression coverage: `internal/service/conversation_channel_carryover_test.go` (approved user gets intro + menu, no confirmation hijack; unapproved user still onboards) and `internal/store/store_mark_channel_integration_test.go` (stamp is idempotent, KYC-neutral, and covers WhatsApp/Telegram/Instagram/TikTok).

### Wallets (individual & business)

Every customer has a wallet, and every merchant a business wallet — each a dedicated balance on the double-entry ledger (`2301_user_wallet:<user-id>` / `3101_business_wallet:<merchant-id>`, migration `058_wallet_accounts.sql`, `internal/store/store_wallets.go`). Wallet rows carry metadata and status; every movement is a balanced ledger posting, so a wallet can never diverge from the append-only journal.

- **Individual wallet lifecycle (L0 → L1).** The wallet is opened **pending** at the user-creation milestone — the moment the L0 KYC profile is created (`EnsureKYCProfile`) — and **activated** when the identity ladder reaches L1 (`AdvanceKYCTier`), which unlocks money-out. Money-in is never blocked by activation state: a refund or individual-pay recipient credit lands in the wallet even while pending.
- **Business wallet on KYB verification.** The business wallet is created **active** when KYB verification approves the merchant (`AdvanceKYBTier`, `ReviewKYBProfile`), and settlement defensively ensures one for every merchant at cut time.
- **Receiving.** Refunds credit the customer's wallet (`dr 2100 / cr 2301_user_wallet:<user>`), and an individual-pay recipient's share is credited to their wallet (`dr 2300 / cr 2301_user_wallet:<recipient>`) instead of a direct external payout — the recipient cashes out from the wallet.
- **Outbound.** A settlement cut credits the merchant's business wallet (`dr 3200 / cr 3101_business_wallet:<m>`, net of the settlement fee); the payout then discharges the wallet (`dr 3101_business_wallet:<m> / cr 1100`) when the provider confirms. Individual money-out is a wallet withdrawal (`dr 2301_user_wallet:<user> / cr 1100`) that reserves the money-out allowance and enforces the active-wallet and balance checks.
- **Fund wallet (send money to wallet).** The main menu's "Fund wallet" flow (also triggered by *fund wallet* / *top up*) takes an amount and a rail — card or bank transfer, both completed on the secure checkout — and mints a payment against the inactive `xego-wallet-topup` system merchant (migration 059), so the money-in allowance and gateway verification apply exactly like any other collection. Once verified, a `wallet_topup` post-success hook credits the payer's wallet from the customer float (`dr 2100 / cr 2301_user_wallet:<user>`) for the full amount. The credit shares the payment's journal ref, so it is replay-safe and a refund unwinds it with the money-in reversal — the wallet is never double-credited.
- **Pay from wallet.** "Pay from wallet" is a payment method in the collection picker (alongside card and bank transfer). It is billed under the card fee channel, confirmed inline with no hosted checkout, and the money-in posting debits the payer's wallet (`dr 2301_user_wallet:<user> / cr 2100`) atomically with the success transition — the wallet must be active (L1+) and hold the full charge, or the confirmation fails cleanly. Wallet payments skip the money-in reservation at draft time (the funds are already in the platform); the money-out ceiling is enforced at confirmation (`ConfirmWalletPayment`). Refunds of wallet-funded payments return the money via the ledger reversal alone, so the wallet is never double-credited.
- **CLI.** `go run ./cmd/demo wallet-balance <phone>` prints a wallet's status and balance; `go run ./cmd/demo wallet-withdraw <phone> <amount-kobo>` moves money out through the payout rail (idempotent by journal ref, allowance released on failure). Reconciliation counts a wallet debit as the money-in posting for wallet-funded payments and unwinds wallet top-ups on refund like any other payment.

### Backups & point-in-time recovery

PostgreSQL WAL is archived to a local directory (`deploy/pg-archive-wal.sh` as `archive_command`), and `deploy/backup.sh` takes a `pg_basebackup` full backup and ships base + WAL to an S3-compatible bucket (OCI Object Storage, AWS S3, MinIO) via rclone. Defaults: 30-day retention (`BACKUP_RETENTION_DAYS`), RPO < 1h (`BACKUP_RPO`). Restore instructions live in `deploy/RESTORE.md`.

```env
BACKUP_BUCKET=replace-with-bucket-name
BACKUP_PREFIX=whatsapp-payment
BACKUP_RETENTION_DAYS=30
BACKUP_RPO=1h
BACKUP_DIR=/var/lib/xego-backup
RCLONE_REMOTE=xegobackup
```

Configure the rclone remote once (`rclone --config /etc/xego-backup/rclone.conf config`), then run `bash deploy/backup.sh --restore-check` for a first verified backup. Docker Compose ships a one-shot `backup` service (`docker compose run --rm backup`) and enables WAL archiving on the `db` service automatically.

### WhatsApp Cloud API

- Callback URL: `https://<host>/webhooks/whatsapp`
- Verify token: the exact `WHATSAPP_VERIFY_TOKEN`
- Subscribe the app to the `messages` field.
- Configure the permanent/system-user access token and phone-number ID.
- Set `WHATSAPP_GRAPH_VERSION` explicitly to a currently supported version from the Meta app dashboard; production has no silent version default.
- Create an English utility template named by `WHATSAPP_STATUS_TEMPLATE` with four body parameters:
  1. status
  2. amount
  3. merchant
  4. receipt URL

The service validates `X-Hub-Signature-256` against the unmodified request body.

### Web flows & WhatsApp messaging cost (2 messages per transaction)

Every transaction started from WhatsApp runs in the **two-message model** (migration `060_web_flows.sql`): the chat sends one link message (a CTA URL button to `/w/<token>`), the customer completes the flow in the browser on a signed capability-token page, and the chat receives one confirmation message with the receipt and a `wa.me` return link. Multi-step detail — merchant/service/event pickers, invoice line items, thrift setup, data plans, KYC identity fields, payment-method review — happens on the web page, never in paid chat messages.

- **Flows converted to the browser:** merchant payment, invoice generation and invoice payment, thrift create/join/contribute, mobile data, individual pay, wallet top-up, onboarding, individual (KYC) upgrade, merchant registration, and KYB upgrade requests. The chat FSM is unchanged underneath (`WEB_FLOWS_ENABLED` plus per-flow `WEB_FLOWS_DISABLED_FLOWS`, e.g. `pay,topup`). Telegram and SMS always keep the chat flow; rollback is a flag flip.
- **Capability tokens, no login.** Each `/w/<token>` flow is minted only in response to a user-initiated chat message; the token is an opaque, expiring capability bound to the user (like checkout tokens), so no separate web login exists. Money paths reuse the same `PaymentService`/`Store` calls the chat flow uses — the browser never creates a new ledger or payment path. Wallet payments confirm inline on the page; card/bank-transfer payments redirect to the existing hosted checkout, and gateway verification completes the flow and sends the confirmation (guarded, so the return page and the webhook can never double-send).
- **Message cost meter.** Every outbound customer message is recorded in `message_log` with a flow tag, and the admin console (`/admin/messaging` → *Messaging*) shows per-flow message counts, transactions, the **average messages per transaction**, and the estimated Meta cost priced with configurable naira-per-message rates:

```env
WEB_FLOWS_ENABLED=true
WEB_FLOWS_DISABLED_FLOWS=        # comma list, e.g. topup,pay
MESSAGE_LOG_ENABLED=true
MESSAGE_COST_SERVICE_NGN=14      # Nigeria estimate @ $0.0101/msg, Oct 2026 rate card
MESSAGE_COST_MARKETING_NGN=84    # Nigeria estimate @ $0.0620/msg
```

Meta's USD rate card is the source of truth; the naira figures are display estimates only and stay configurable rather than hard-coded.

### Telegram Bot API

- Create a bot with BotFather and set `TELEGRAM_ENABLED=true`.
- Store `TELEGRAM_BOT_TOKEN` and a random `TELEGRAM_WEBHOOK_SECRET`.
- Webhook URL: `https://<host>/webhooks/telegram`
- Register the webhook:

```bash
curl -X POST "https://api.telegram.org/bot$TELEGRAM_BOT_TOKEN/setWebhook" \
  -d "url=$BASE_URL/webhooks/telegram" \
  -d "secret_token=$TELEGRAM_WEBHOOK_SECRET" \
  -d "drop_pending_updates=true"
```

The service validates `X-Telegram-Bot-Api-Secret-Token` before accepting Telegram updates.

### Instagram Messaging

- Requires a professional Instagram account linked to a Facebook Page and a Meta app with the `instagram_manage_messages` permission. Set `INSTAGRAM_ENABLED=true`.
- Store `INSTAGRAM_APP_SECRET`, `INSTAGRAM_ACCESS_TOKEN`, `INSTAGRAM_IG_ID` (the professional account's ID), and a random `INSTAGRAM_VERIFY_TOKEN`.
- Webhook URL: `https://<host>/webhooks/instagram` — subscribe to the `messages` field. Meta's subscription verification (hub.mode/hub.verify_token/hub.challenge) is answered on GET; event POSTs are authenticated with `X-Hub-Signature-256` (HMAC-SHA256 of the raw body using `INSTAGRAM_APP_SECRET`).
- Instagram gets full web flows (link-button messages render as generic templates), quick replies for interactive menus, and inbound image/audio attachments feed the same OCR/STT pipeline as WhatsApp.
- Identity: customers are keyed by their Instagram-scoped ID (IGSID); an email confirmed during onboarding links the handle to an existing Xego account so receipts, wallet, and KYC history follow the customer across channels.

### Facebook Messenger

- Requires a Facebook Page with messaging enabled and a Meta app with the Messenger product (pages_messaging). Set `FACEBOOK_MESSENGER_ENABLED=true`.
- Store `FACEBOOK_MESSENGER_APP_SECRET`, `FACEBOOK_MESSENGER_ACCESS_TOKEN` (Page access token), `FACEBOOK_MESSENGER_PAGE_ID` (the Page that owns the channel), and a random `FACEBOOK_MESSENGER_VERIFY_TOKEN`.
- Webhook URL: `https://<host>/webhooks/facebookmessenger` — subscribe to the `messages` field. Meta's subscription verification (hub.mode/hub.verify_token/hub.challenge) is answered on GET; event POSTs are authenticated with `X-Hub-Signature-256` (HMAC-SHA256 of the raw body using `FACEBOOK_MESSENGER_APP_SECRET`).
- Messenger shares the Instagram Messaging Send API, so the channel gets the same capabilities: full web flows (link-button messages render as generic templates), quick replies for interactive menus, and inbound image/audio attachments feed the same OCR/STT pipeline as WhatsApp. Note the standard 24-hour messaging window: outbound messages require the customer to message first (message tags for `CONFIRMED_EVENT_UPDATE`, `ACCOUNT_UPDATE`, and `POST_PURCHASE_UPDATE` were retired by Meta in April 2026).
- Identity: customers are keyed by their Page-scoped ID (PSID); an email confirmed during onboarding links the handle to an existing Xego account so receipts, wallet, and KYC history follow the customer across channels.

### TikTok Business Messaging

- Requires a TikTok for Business app with the Business Messaging product and an access token. Set `TIKTOK_ENABLED=true`.
- Store `TIKTOK_APP_SECRET` and `TIKTOK_ACCESS_TOKEN` (and optionally `TIKTOK_API_BASE`, default `https://open.tiktokapis.com`).
- Webhook URL: `https://<host>/webhooks/tiktok` — event POSTs are authenticated with the `TikTok-Signature` header (`t=<unix>,s=<hex>` where the signature is HMAC-SHA256 of `"<t>.<body>"` keyed with `TIKTOK_APP_SECRET`); timestamps older than 5 minutes are rejected to bound replay.
- The platform has no interactive DM primitives: buttons, lists, and templates degrade to numbered text menus and plain links, so every Xego flow works from TikTok with a text-menu UX. Web flows are disabled for this channel; the chat FSM drives the whole transaction.
- Identity: customers are keyed by `open_id` with the account-level `union_id` stored for cross-app resolution.

### Interswitch Web Checkout

- Use a TEST-mode integration for the demo and set `INTERSWITCH_CHECKOUT_MODE=TEST`.
- Complete the merchant, pay item, and webhook secret fields in `.env` (`INTERSWITCH_QUICKTELLER_MERCHANT_CODE`, `INTERSWITCH_QUICKTELLER_PAY_ITEM_ID`, `INTERSWITCH_WEBHOOK_SECRET`).
- Webhook URL: `https://<host>/webhooks/interswitch` — Interswitch POSTs signed JSON events (`TRANSACTION.CREATED`, `TRANSACTION.UPDATED`, `TRANSACTION.COMPLETED`) here. The body is authenticated with an HMAC-SHA512 digest sent in the `X-Interswitch-Signature` header, recomputed with the dashboard webhook secret (`INTERSWITCH_WEBHOOK_SECRET`, distinct from `INTERSWITCH_CLIENT_SECRET`). A missing or invalid signature is rejected with `401`. Configure the webhook in the Quickteller Business dashboard (Developer Tools → Webhooks → Transactions) and reply to the event with an empty `200` (Interswitch retries up to 5× on non-200).
- Return URL: `https://<host>/payments/return` — the customer-facing redirect after checkout.

Cards collect through the **Hosted Fields** SDK (`INTERSWITCH_CHECKOUT_RENDER=hosted_fields`, the default), which renders Interswitch's secured fields in inline iframes so card data never touches the platform; set `INTERSWITCH_CHECKOUT_RENDER=legacy` for the Web Checkout redirect form, which posts to Interswitch only when the customer deliberately taps **Continue to Interswitch** (no page-load auto-submit). Both pages offer an inline change-payment-method link when the payment came from a browser web flow.

The webhook and the return-page callback never mark a transaction successful by themselves: only a terminal `TRANSACTION.COMPLETED` webhook triggers a confirmation, and the outcome is always established by an authoritative server-side requery (`gettransaction.json`) before success is written. A background reconciler (`Reconcile`) re-checks any Interswitch payment still unresolved after 30s as a safety net.

### SMS data request codes

- Enable with `SMS_ENABLED=true`.
- Webhook URL: `https://<host>/webhooks/sms`
- Send the shared secret in `X-SMS-Webhook-Secret` or `X-Xego-SMS-Secret`.
- JSON payload fields: `id` or `message_id`, `from` or `sender`, and `body` or `text`.
- Form-encoded payloads with the same field names are also accepted.

Supported inbound SMS commands:

```text
DATA MTN MTN1GB 08031234567
PLANS MTN
STATUS XG-DATA-8K2Q
DATA HELP
```

The SMS MVP returns the reply text from the webhook response. A live outbound SMS sender can be connected later without changing the order lifecycle.

### VTPass sandbox data fulfilment

The default data provider is the local simulator. To use VTPass sandbox:

```env
DATA_PROVIDER=vtpass
VTPASS_BASE_URL=https://sandbox.vtpass.com/api
VTPASS_API_KEY=replace-with-vtpass-api-key
VTPASS_PUBLIC_KEY=replace-with-vtpass-public-key
VTPASS_SECRET_KEY=replace-with-vtpass-secret-key
VTPASS_TIMEOUT=45s
```

In the VTPass sandbox dashboard, enable API access and whitelist the data products. To import all currently available MTN, Airtel, Glo, and 9mobile bundles into Xego, run:

```bash
go run ./cmd/demo sync-vtpass-data-plans
```

On the server, use a root shell to read the protected env file safely:

```bash
sudo bash -c 'set -a; source /etc/whatsapp-payment.env; set +a; /opt/whatsapp-payment/whatsapp-payment-demo sync-vtpass-data-plans'
```

The sync stores each VTPass `variation_code` as `data_plans.provider_sku`, and generates an SMS-safe Xego plan code from it. You can inspect imported bundles with:

```sql
SELECT n.code AS network, p.code, p.display_name, p.provider_sku, p.price_kobo
FROM data_plans p
JOIN data_networks n ON n.id = p.network_id
ORDER BY n.sort_order, p.sort_order;
```

The VTPass adapter maps Xego networks to `mtn-data`, `airtel-data`, `glo-data`, and `etisalat-data`, sends the plan `provider_sku` as `variation_code`, and uses the Xego request code to create a VTPass `request_id`. If VTPass times out before returning headers, Xego keeps the order pending/retryable and stores the attempted `request_id` so the next retry does not create a second VTPass transaction.

Large VTPass catalogs are shown in chat as paged lists. Customers can select visible plans, tap next/previous page, or type a search term such as `1GB`, `2GB`, `weekly`, or `monthly`.

Optional VTPass callback URL:

```text
https://<host>/webhooks/vtpass
```

If `VTPASS_WEBHOOK_SECRET` is set, Xego validates the `X-VTPass-Webhook-Secret` header (never a query parameter) against it. VTPass callbacks are recorded in `/admin/webhooks` and can mark pending data orders fulfilled or failed by provider reference/request id.

## Partner API

Merchants initiate card payments server-to-server and poll or verify them. Credentials are minted in the merchant dashboard (`/merchant/settings` → **Partner API keys**); the plaintext key is shown exactly once. Only the SHA-256 hash of the key is stored, so a lost key must be revoked and recreated.

Base path: `/api/v1`. Requests are rate limited per key (`RATE_LIMIT_API_KEYS_PER_MINUTE`, default 300).

### Authentication

Every request carries three headers, with the key doubling as the HMAC signing secret:

- `X-Xego-Key`: the API key, e.g. `xeg_sk_test_...` (test) or `xeg_sk_live_...` (production)
- `X-Xego-Timestamp`: current unix seconds (requests outside a 5-minute window are rejected)
- `X-Xego-Signature`: lowercase hex `HMAC-SHA256(key, METHOD\nPATH\nTIMESTAMP\nBODY)` where `METHOD` is uppercase (`POST`/`GET`), `PATH` is the escaped request path (`/api/v1/payments`), and `BODY` is the raw request body (empty for `GET`)

```text
POST /api/v1/payments
X-Xego-Key: xeg_sk_test_...
X-Xego-Timestamp: 1720000000
X-Xego-Signature: <hex hmac>

{"reference":"order-123","amount":{"value":50000,"currency":"NGN"},"customer":{"phone":"+2348012345678","email":"buyer@example.com"}}
```

### Endpoints

- `POST /payments` — initiate a card payment. Idempotent on `reference` (replaying the same reference returns the existing payment). Body fields: `reference` (required, ≤64 chars, the merchant's idempotency key), `amount.value` in kobo / `amount.currency` (`NGN`), `customer.phone` (E.164) and optional `customer.email`, optional `idempotency_key`, `redirect_url`, and `metadata` (opaque object echoed into the payment record).
- `GET /payments/{reference}` — current payment state.
- `POST /payments/{reference}/verify` — re-check the payment against the gateway and return the authoritative status.
- `POST /invoices` — create an invoice from line items. Idempotent on the optional `reference` (max 64 chars, uppercased; replaying returns the existing invoice). Body fields: `items` (required; each `{description, quantity, unit_amount}` in kobo), optional `reference`, `delivery_fee`, `currency` (`NGN`), `due_at` (RFC 3339), and `customer.phone` / `customer.email`. Returns the invoice with `status`, `amount`, `amount_paid`, `items`, and a `pay_link` (`wa.me` deep link).
- `GET /invoices/{reference}` — current invoice state, including `amount_paid`.
- `POST /checkouts` — mint a general request-money link for an individual. No merchant or customer is bound at creation: the payer is resolved when someone opens the link. Body fields: `amount.value` (required, in kobo) / `amount.currency` (`NGN`), optional `reference` (≤64 chars, uppercased; replaying returns the existing checkout), `note` (≤500 chars), `redirect_url`, and `expires_at` (RFC 3339; past dates rejected). Returns the checkout with `status` (`open`), `checkout_url` (the public `/link/{token}` page), and — once resolved — `payment_id` / `payment_status`.
- `GET /checkouts/{reference}` — current checkout state. When a payer resolves the link a payment is created against the payee merchant; terminal payment success marks the checkout `paid`.
- `GET /balance` — the authenticated merchant's settlement position, derived from the append-only ledger (each posting is merchant-scoped). `available_balance.value` is the net merchant payable (kobo): money collected on the merchant's behalf that has not been settled out or reversed. `ledger` breaks the position down per account (`net`, `debits`, `credits` in kobo). Response:
  ```json
  {
    "currency": "NGN",
    "available_balance": {"value": 250000, "currency": "NGN"},
    "ledger": {
      "1100_operating_bank": {"net": 250000, "debits": 250000, "credits": 0},
      "2100_customer_float": {"net": 0, "debits": 250000, "credits": 250000},
      "3100_merchant_payable": {"net": -250000, "debits": 0, "credits": 250000}
    }
  }
  ```
- `POST /settlements` — cut a settlement batch. Freezes the merchant's succeeded, un-batched payments into a batch (merchant goes `3100 merchant_payable` → `3200 settlement_payable`). Idempotent on `batch_no` (replaying the same batch number returns the existing batch). Body fields: `batch_no` (required, ≤64 chars), optional `cutoff_at` (RFC 3339). Returns the batch with `batch_no`, `total.value` (kobo), `line_count`, `status` (`open`), and `batched_payments` (references of the included payments).
- `GET /settlements/{batch_no}` — batch state, including `status` (`open` / `scheduled` / `processed` / `failed`), totals, and each included payment.
- `POST /settlements/{batch_no}/payout` — request payout for an open batch to the merchant's default active settlement account. Returns the payout (queued → dispatched by the settlement worker → `completed` / `failed`).
- `POST /settlements/{batch_no}/payout/reverse` — reverse a failed/processing payout, reopen its batch, and (merchant-only) release the funds back to `3100 merchant_payable`; a fresh payout can then be requested. Operator-only variant adds a reason.
- `GET /payouts/{reference}` — payout state (`queued` / `processing` / `completed` / `failed` / `reversed`), destination account, and rail `external_ref`.
- `POST /settlement-accounts` — register a payout destination. Body fields: `bank_code` (NIP bank code, e.g. `044`), `account_number`, `account_name`. The first account becomes the merchant's default; payouts target the default active account.
- `GET /settlement-accounts` — the merchant's settlement accounts with `status` (`pending` / `active` / `disabled`) and `is_default`.

Payout rail: Interswitch NIP single transfer (`PAYOUT_PROVIDER=interswitch`, the only accepted value) — the batch number is the provider idempotency key, so a redelivered payout request settles once; a declined attempt is recorded on the payout (`last_error`) and the batch stays scheduled for retry. Production also requires `INTERSWITCH_TRANSFER_BASE_URL` and `INTERSWITCH_SOURCE_ACCOUNT`. Admin console (`/admin/settlements`) lists all accounts/batches/payouts and allows account approval/disabling and payout retry/reverse.
- `POST /payments/{reference}/refund` — full refund for a succeeded payment. The payment must not be in a scheduled/processed settlement batch (reverse the payout first). Emits `payment.refunded`, posts a ledger reversal, and transitions the payment to `refunded`. Returns the refund with `status` (`pending` → `succeeded` once the Interswitch refund API confirms). Body: optional `reason`.
- `GET /refunds/{id}` — refund status.
- `GET /disputes` — list the merchant's disputes.
- `GET /disputes/{id}` — dispute detail.

Refund rail: Interswitch refund API (`REFUND_PROVIDER=interswitch`, the only accepted value); the provider refund id is recorded when the API confirms. Admin console (`/admin/refunds`) lists all refunds with a "Fail" action for pending refunds. Admin console (`/admin/disputes`) lists all disputes with "Won"/"Lost" resolution actions.
- Settlement fee: configurable via `SETTLEMENT_FEE_BPS` (default 250 = 2.5%). Fee is calculated at batch-cut time and recorded as a separate ledger entry (`dr 3200 / cr 5200_settlement_fees`). The payout amount is always `total_kobo - fee_kobo`. Batch API response includes `fee` and `payout_amount` objects.
- SIEM export: `/admin/siem` provides a unified view of domain events (`business_event_outbox`) and privileged actions (`audit_logs`). Filter by topic prefix, source, merchant ID, or time range. Export as CSV or JSON via `/admin/siem/export?format=csv|json`.
- Analytics: `/admin/analytics` dashboard with daily revenue, merchant settlement summaries, transaction volume, and payout history. Filterable by date range with CSV export per report section.

Responses are JSON. `status` values match the internal lifecycle (`awaiting_confirmation`, `initialized`, `pending`, `succeeded`, `failed`, ...); `checkout_url` is the branded hosted checkout page the customer should open. Errors use an envelope: `{"error":{"code":"...","message":"..."}}` with `code` values such as `unauthorized`, `invalid_request`, `amount_out_of_range`, `not_found`, `rate_limited`.

### Webhook notifications

When a payment reaches a terminal state (`succeeded` / `failed`), Xego POSTs the event to the merchant's callback URL, configured in the merchant dashboard (`/merchant/settings` → **Webhook notifications**). The webhook signing secret is minted there and shown exactly once; it is sealed at rest. Set a *test* endpoint (e.g. a local `ngrok http 8080` tunnel to your dev machine) to observe deliveries.

```text
POST https://shop.example.com/xego/webhook
Content-Type: application/json
X-Xego-Event: payment.succeeded
X-Xego-Signature: <lowercase hex HMAC-SHA256(webhook_secret, body)>

{"reference":"ORD-8371","payment_id":"7f1c...","status":"succeeded","amount":{"value":250000,"currency":"NGN"},"paid_at":"2026-08-12T10:05:00Z","receipt_url":"https://pay.xego.ng/receipts/<token>"}
```

Verify the signature before trusting any payload; recompute `HMAC-SHA256(secret, body)` with the raw body bytes and compare case-insensitively (identical contract to the payment webhook validators). Failed payloads carry no `paid_at` or `receipt_url`. Deliveries are durable and retried with exponential backoff (2, 4, 8, 16, 32 minutes); a delivery that still fails after the cap is dead-lettered as `failed` in `merchant_webhook_deliveries` for operators to inspect.

## Manual acceptance script

1. Message the configured WhatsApp number or Telegram bot. Use `/start` on Telegram.
2. Send name and email (one message: `Ada Obi\nada@example.com`, or separately).
3. Confirm the WhatsApp number or Telegram account.
4. Choose **Register merchant**, complete the 6-digit email OTP, then send business name, category, and description **in one message** (`Name: Ade's Kitchen` / `Category: Food` / `Description: ...` — a garbled message is re-asked by field without losing what was captured), then confirm the request appears in `/admin/merchants`.
5. Choose **Make payment**. The flow opens on one page: type an instruction into the AI bar (or use the file/camera/mic icons), pick the merchant, and enter an amount from ₦100 to ₦100,000. If the merchant list is long, type a merchant name/category to search. Recently selected merchants appear first. If the merchant sells named services or tickets, tapping a payment option continues to an item page first — nothing is charged for an unchosen item.
6. Tap one of the payment-option buttons on the page — **Pay … with card**, **Bank transfer**, or **Pay from wallet** — the amount and rails render together, no separate review hop.
7. For card checkout, the button opens the secure Interswitch payment page directly; complete the provider flow there.
8. For bank transfer, the button opens the Interswitch checkout (or the one-time virtual-account instructions); Xego verifies the result before issuing your receipt.
9. Confirm that the chat reports the final result and the receipt URL displays the same status and provider.
10. Sign into `/admin/login` and inspect metrics, payments, masked users, merchants, and webhook processing.
11. Replay the Interswitch webhook (signed `TRANSACTION.COMPLETED`) and confirm the payment and notification are not duplicated.
12. Choose **Buy Data**, select a network and plan, enter a beneficiary phone number, pay, and confirm the data order becomes fulfilled after payment success.
13. Post an SMS command to `/webhooks/sms` and confirm the response contains a request code and checkout URL.

Invoice demo checks:

1. After admin approval, choose **Generate invoice** in chat.
2. Use one of the allowed demo customer WhatsApp numbers: `+2347061975340` or `+2348033072780`.
3. Add customer email, one or more line items, quantities, unit prices, and delivery fee.
4. Confirm the generated invoice link renders at `/invoices/{reference}`.
5. From the customer chat, send `PAY XG-INV-...`.
6. Choose either the full balance or a partial/split amount, then pay by card checkout or bank transfer.
7. Confirm the invoice remains partially paid until total collected equals the invoice total, and that each contribution has its own receipt.

Thrift demo checks:

1. (Any channel, chat) Confirm a normal customer can still pay merchants, buy data, and pay invoices after only WhatsApp/Telegram account confirmation.
2. (WhatsApp/Instagram: browser flow at `/w/<token>` - chat sends one link, then Email, Verify, Profile, Review, and ID run on the page. Telegram/TikTok: the same steps run as chat turns.) Choose **Become individual**, verify the email OTP, then send legal name, date of birth, gender, address, and occupation **in one chat message** (e.g. `Name: Ada Obi` / `DOB: 1992-05-24` / `Gender: Female` / address / `Occupation: Trader`). Photo ID type + number, BVN + NIN, and the Tier-3 EDD set (utility reference or `SELF-DECLARED`, plus source of funds) are likewise one message per gate; only the final liveness confirm is its own turn. The Tier-1 profile records the declaration as customer-declared details — there is no approval step.
3. (WhatsApp/Instagram: browser flow - Name, Amount, Frequency, Size, Review. Telegram/TikTok: chat steps, or one message `Name, Amount, Frequency, Members`.) Enter the group name, fixed contribution amount, weekly/monthly frequency, and 2-12 target members.
4. (Any channel, chat) Share the group name (or its `/thrift/<name>` link). Members join with `JOIN <group name>` - for example `JOIN Office Pool`. Thrift groups are addressed by name; Xego issues no invite-code string.
5. (Any channel, chat - activation stays in chat by design) When all members have joined, the creator sends `START <group name>` (or `ACTIVATE <group name>`) and enters the payout rotation order.
6. (WhatsApp/Instagram: browser Contribution, Review, Pay. Telegram/TikTok: chat method prompt.) Members pay the current cycle with `CONTRIBUTE <group name>`, then choose card checkout or bank transfer.
7. (Admin console) Confirm `/admin/thrift` shows groups, contributions, and pending simulated payouts.
8. (Admin console) Mark the simulated payout completed in `/admin/thrift`; Xego opens the next cycle until every member has received one payout.

## Security and retention

- Card number, CVV, PIN, OTP, balances, and reusable authorization data are never stored.
- Webhook bodies are read once for signature verification; only normalized provider event/reference data and normalized chat message fields are queued.
- Admin sessions store only token hashes and use secure, HTTP-only, same-site cookies in production.
- Personally identifiable records are removed after 90 days by the daily retention worker or `retain` command.
- Receipt URLs are unguessable bearer capabilities. Do not publish them.

## Production limitations

This build is not a licensed payment processor. Before live-money use, add KYC, AML monitoring, merchant onboarding, disputes, refunds, payouts, ledger, settlement, reconciliation reports, and live-money authorization controls.
