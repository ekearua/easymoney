# Bulk payment recipient intake link - plan

## Goal

A merchant (owner or records role) generates a one-time public link and sends it
to a recipient. The link opens a form with the same fields as the current
recipient record. On a successful submit the link is consumed. The submission
lands in a staging table, is cleaned/validated there, and is only promoted to
the merchant's recipient list (`center_users`) after review. Promotion does not
make the recipient payable; the records role must still mark the record
`verified`.

## What exists today (grounding)

- Recipients live in `center_users` (migrations `088_bulk_payments.sql`,
  `109_recipient_records.sql`): unique `(merchant_id, phone_e164)`, identity
  numbers (`bvn`, `nin`, `vin`) sealed with AES-GCM through `store.sealValue`
  plus HMAC blind indexes (`store.blindIndex`), bank details, geography
  (`state`, `lga`, `ward`, `polling_unit`), `source`, `source_file`,
  `verification_status` (`unverified|verified|rejected`), optional `center_id`.
- Only `verified` records are payable: `buildRecipientWhere(..., forceVerified)`
  in `CountBulkRecipients` / batch drafting (`DraftFromFilter`), and item payout
  checks Tier 2 KYC.
- Current intake paths: manual edit (`merchantRecordSave`), CSV/XLSX import
  (`bulk_records.go`, `bulk_records_import.go`), center upload
  (`merchantBulkRecipientUpload`). All write straight to `center_users` via
  `UpsertBulkRecipient`; the only validation is a non-empty phone number.
  Import never stages, normalizes identity formats, or deduplicates beyond
  the unique indexes. Editing resets verification to `unverified`.
- Public routes already use the public rate-limit class per IP
  (`publicLimit`, `RateLimitPublicPerMinute`) and the global `securityHeaders`
  (`X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, strict CSP).
  `accessLog` logs the raw URL path, so a token placed in a path would leak
  into logs today.
- Public-link prior art: `/bulk/loc` (unauthenticated capability), `/w/{token}`
  (`web_flows`, raw token stored in DB, atomic-ish status updates). Merchant
  invites hash tokens (`HashMemberInviteToken`) and are a better model.

## Form fields (parity with present user fields)

From `merchant_record_detail.html` / `merchant_records.html` / the Records
Template; system fields are never accepted from the public form:

| Field | Notes |
| --- | --- |
| `phone` | required, canonicalized to E.164 |
| `name` | display name |
| `bvn`, `nin`, `vin` | required; validated (11 digits for BVN/NIN, INEC VIN format); sealed at rest |
| `account_number`, `bank_name`, `account_name` | required. `bank_code` is **never asked for**: the form offers `bank_name` as a picker/search over the server's bank directory (`store.SearchBanks`), and the server resolves the canonical code during cleaning. Free-typed bank names go through `service.ResolveBank`; ambiguous or unknown names go to `needs_review` where the records role picks from the directory. Account name is checked via the existing provider `NameEnquiry(accountNumber, bankCode)` at review time, not on the public request |
| `state`, `lga`, `ward`, `polling_unit` | required; geography used by filters |

Not user-submitted: `merchant_id`, `center_id`, `bank_code` (derived),
`source`, `source_file`, `verification_status`, `verification_note`, `user_id`.

`bank_code` stays on `center_users` because `payBulkItemBank` and the
name-enquiry lookup require it; it is simply derived at cleaning time instead
of collected from the public.

## Data model (new migration `121_bulk_recipient_intake.sql`)

### `bulk_intake_links`
- `id uuid pk`
- `merchant_id uuid not null references merchants(id) on delete cascade`
- `created_by uuid` (owner/member id, nullable if owner has no member row)
- `created_by_member uuid references merchant_members(id)`
- `token_hash text not null unique` (SHA-256 of a 32-byte random token; raw token never stored)
- `token_prefix text not null` (first 8 chars for operator identification only, optional)
- `label text not null default ''` (e.g. "Ward 3 campaign")
- `status text not null check (status in ('active','used','revoked','expired'))`
- `max_submissions int not null default 1 check (max_submissions > 0)`
- `submission_count int not null default 0`
- `expires_at timestamptz not null`
- `consumed_at timestamptz`, `revoked_at timestamptz`, `revoked_by uuid`
- `created_at timestamptz not null default now()`
- indexes: `(merchant_id, created_at desc)`, partial `(status) where status='active'`

### `bulk_intake_submissions` (staging / cleaning table)
- `id uuid pk`
- `link_id uuid not null references bulk_intake_links(id)`
- `merchant_id uuid not null references merchants(id) on delete cascade`
- raw submitted columns (all text, trimmed), with `phone_e164 text not null`
  as the normalized copy:
  `phone_e164, display_name, bvn_sealed, nin_sealed, vin_sealed, account_number_sealed, bank_name, bank_code, account_name, state, lga, ward, polling_unit`
  (seal identity numbers and account number with the existing data key; keep
  them unreadable in plaintext dumps)
- `cleaning_status text not null default 'pending' check (cleaning_status in ('pending','clean','needs_review','rejected','promoted'))`
- `cleaning_errors jsonb not null default '[]'`
- `duplicate_of uuid references center_users(id)`
- `promoted_recipient_id uuid references center_users(id)`
- `reviewed_by_member uuid references merchant_members(id)`, `reviewed_at timestamptz`, `review_note text`
- `submitted_ip_hash text`, `submitted_ua_hash text` (salted hashes, never raw IP/UA)
- `consent_at timestamptz not null`
- `created_at timestamptz not null default now()`, `updated_at timestamptz not null default now()`
- indexes: `(merchant_id, cleaning_status, created_at desc)`, `(phone_e164)`,
  `(link_id)`, unique partial `(link_id) where cleaning_status <> 'rejected'` is
  **not** wanted; single-use is enforced on the link row instead.

## Flow

### 1. Merchant creates the link
- Route: `POST /merchant/records/intake-links` (or `/merchant/payables/...`)
  behind existing merchant auth + CSRF + records/owner role guard. Tenant
  scoping from session only.
- Input: optional label, optional TTL. TTL clamped to config
  (`BULK_INTAKE_LINK_TTL` default 24h, hard max 7d); per-link TTL can be set
  when generating. `max_submissions` fixed at 1 (one link per person).
- Decisions locked: owner + records role create/revoke; every submission
  reviewed by records; all form fields required; no `bank_code` field;
  existing CSV/XLSX uploads also route through the same staging/cleaning table;
  neutral Faya-branded public page; 30-day staging retention + consent notice;
  built-in bot controls only for v1 (see below).
- Server generates `crypto/rand` 32 bytes -> base64url token, stores only
  `sha256(token)`, returns the URL once:
  `BaseURL + "/r/" + token`.
- Audit: `merchant.records.intake_link_created` with link id + label only (never
  the token). List links (masked) and `POST .../revoke`.

### 2. Recipient opens the form
- `GET /r/{token}` under `publicLimit` with an extra per-token limiter.
- Resolve `sha256(token)`, check `status='active' and expires_at > now()`.
  Invalid/expired/revoked/used all return the **same** 410 page (no token
  existence oracle).
- Valid: render `bulk_intake_form.html` with the parity fields. No token in
  HTML other than the form's own action URL; no third-party assets, no
  analytics, no JS required. Response headers: `Cache-Control: no-store`,
  `X-Robots-Tag: noindex`, existing CSP + `base-uri 'self'; object-src 'none'`.
- Tokens live in the path; update `accessLog` to redact `/r/{token}` (log
  route pattern or `token_prefix`/hash instead of raw path). Never put the
  token in a query string.

### 3. Recipient submits; link expires
- `POST /r/{token}`: bounded read (e.g. 16 KB), `application/x-www-form-urlencoded`
  only, same-origin check (`Origin`/`Sec-Fetch-Site` when present), honeypot
  field, per-IP and per-token rate limits.
- Validate + normalize input in memory first.
- One transaction:
  1. `UPDATE bulk_intake_links SET status='used', consumed_at=now(),
     submission_count=submission_count+1
     WHERE token_hash=$1 AND status='active' AND expires_at > now()
     AND submission_count < max_submissions RETURNING id, merchant_id, label`
     — zero rows means the link is no longer usable (concurrent submits: exactly
     one wins).
  2. `INSERT INTO bulk_intake_submissions(...)` with `sealValue` for identity
     numbers/account number.
- Success: one neutral confirmation page ("Received, you can close this
  page."), 200, no PII echoed. Link is now dead even if the tab is replayed.
- Invalid input before insert: 422 on the same form with field-level messages,
  link stays active until expiry, but attempts are rate-limited. Never consume
  the link on a failed validation, so a typo does not burn the recipient's link.
- All failure branches return generic copy; server error details go only to
  logs with a request id.

### 4. Cleaning (staging -> review)
- A cleaning step (on-insert or a small worker/job) fills `cleaning_status`,
  `cleaning_errors`, and `duplicate_of`:
  - phone: `domain.CanonicalE164Phone`, reject if invalid/not Nigerian format;
  - BVN/NIN/VIN: length/charset checks in `internal/service/bulk_intake.go`
    (11 digits for BVN/NIN; VIN rules as configured), trim spaces;
  - state/LGA/ward: trim + canonical casing against reference lists if present;
  - bank: resolve the canonical code from the submitted bank name / directory
    choice (`service.ResolveBank` or the exact directory entry); never rely on
    inferring a code from the account-number digits — not every NUBAN encodes
    the bank. Ambiguous/unknown -> `needs_review` with a picker. Run account
    name verification via `NameEnquiry(accountNumber, bankCode)` at review
    time, not on the public request;
  - CSV/XLSX uploads: accept an optional Bank Code column if present and
    verify it against the directory, otherwise resolve from Bank Name the same
    way;
  - duplicates: match `phone_e164` against `center_users` and against earlier
    staging rows for the same merchant; compute the blind-index values only at
    promotion to check BVN/NIN/VIN conflicts; flag conflicts rather than
    overwrite.
- Result: `clean`, `needs_review`, or `rejected` (reason retained only as long
  as the retention window allows).

### 5. Review + promotion
- Merchant records page gets an "Intake submissions" queue scoped by merchant,
  only for records/owner roles, PII masked in lists (same convention as
  `merchantPayableDetail`: BVN/NIN/VIN blank, account number masked).
- Reviewer opens a submission, sees normalized values and any duplicate
  candidate, then chooses **Promote** or **Reject** with a note.
- Promote runs in one transaction: re-validate, insert/merge into `center_users`
  with `source='public_form'`, `source_file='intake:<link id>'`,
  `verification_status='unverified'`, `verified_by_member=NULL`,
  `verified_at=NULL`, set `promoted_recipient_id`, status `promoted`, audit
  `merchant.records.intake_promoted`. Never auto-verify; only the existing
  verification action makes the row payable. On phone conflict, do not silently
  reset verification: show a merge diff and require the reviewer to choose
  explicitly (the existing `UpsertBulkRecipient` semantics reset verification
  on edit).
- Payments role cannot see staging or identity fields.

## Security recommendations

1. **Token strength and storage**: 256-bit random token, base64url; store
   SHA-256 only; never in logs, analytics, error messages, or referrers. Add
   access-log redaction for `/r/*` before shipping. Send the link directly from
   the dashboard (copy button) rather than emailing it through third parties.
2. **Single-use with atomic consume**: conditional `UPDATE ... WHERE
   status='active' AND expires_at > now()` in the same transaction as the
   insert; never a read-then-write check. This is what makes "expires on
   submit" hold under concurrent POSTs and retries.
3. **Short TTL + revocation**: 24h default, hard max, merchant-side revoke;
   expired links sweeper. Uniform 410 response for missing/expired/used/revoked.
4. **No session, no CSRF token needed, but keep origin checks**: the capability
   link is the authorization; still reject cross-origin POSTs via
   `Origin`/`Sec-Fetch-Site` to stop a third-party page from auto-submitting.
   Merchant-side create/revoke/review routes keep the existing CSRF + role
   guards.
5. **Input hardening**: allowlist and length caps per field, phone
   canonicalization, reject unknown fields, body-size limit, content-type
   allowlist, server-side validation only. The form must not accept
   `center_id`, `verification_status`, `source`, `merchant_id`, or any amount.
6. **Abuse controls (v1 recommendation — no third-party CAPTCHA yet)**:
   - Dedicated `intake` rate-limit class (do not share the broad `public`
     bucket with checkout/receipts) keyed per IP **and** per token (e.g. 30
     POST/min/IP, 10 POST/min/token); use the Redis limiter in multi-replica
     deployments.
   - Confirm the edge/proxy overwrites `X-Forwarded-For` so per-IP limits
     cannot be bypassed by client-supplied headers (`middleware.RealIP` trusts
     forwarded headers).
   - Honeypot field + minimum fill-time check; all-fields-required validation
     means junk submissions are cheap to reject before the DB write.
   - The atomic single-use link plus mandatory human review is the primary
     defense: a bot can only create junk staging rows, never a payment, and
     each link accepts one submission.
   - Monitor/alert on 429/410 bursts and per-token invalid attempts.
   - Keep a provider-agnostic bot-check seam (config-off by default). If links
     are ever posted in public campaigns and abuse appears, enable Cloudflare
     Turnstile on that route only: per-route CSP adds
     `script-src https://challenges.cloudflare.com` and
     `frame-src https://challenges.cloudflare.com`; Cloudflare edge rate
     limiting/bot management is the other option since the repo already ships
     `cloudflared`/`compose.edge.yaml`.
7. **PII at rest and in transit**: reuse `sealValue`/`dataKey` for BVN/NIN/VIN
   and account number; require `DATA_ENCRYPTION_KEY` in production (dev
   passthrough must stay dev-only); TLS only and add `Strict-Transport-Security`;
   `Cache-Control: no-store` on token/form/confirmation pages; no PII in logs,
   audit details, or list pages (mask). Keep the public page free of merchant
   or recipient data until the token validates.
8. **Retention and rights**: retention sweep for stale staging rows (e.g. delete
   raw submissions after 30-90 days or once promoted/rejected, per policy);
   ensure DSR erasure covers the staging table and uploaded source file names;
   include a short privacy notice and consent checkbox on the form (NDPA 2023).
9. **Privilege boundaries**: only verified `center_users` rows are payable;
   promotion always lands `unverified`; records role owns promotion and
   verification; payments role never reads identity data; every query scoped by
   `merchant_id` from the session.
10. **Auditability**: hash-chained audit entries for link create/revoke, submit
    (no PII in details), clean result, promote/reject. Monitor the new public
    route as part of the access-log review.

## Implementation touchpoints

- `internal/store/migrations/121_bulk_recipient_intake.sql`
- `internal/store/store_bulk_intake.go`: link create/resolve/revoke, atomic
  consume+insert, list/get submissions, promote/reject, retention sweep; share a
  transactional recipient upsert with `store_bulk_records.go` rather than
  duplicating sealing/index logic.
- `internal/service/bulk_intake.go`: pure validation/normalization + duplicate
  rules (unit-testable without DB).
- `internal/app/bulk_intake.go`: merchant link/review handlers + public
  `GET/POST /r/{token}`; wire routes in `app.go` (merchant group + public
  group with `publicLimit`).
- Templates: `web/templates/bulk_intake_form.html`, confirmation/expired pages,
  `merchant_intake_links.html`, `merchant_intake_review.html`; static JS only
  for progressive enhancement.
- Config: `BULK_INTAKE_LINK_TTL`, `BULK_INTAKE_RETENTION`,
  `BULK_INTAKE_RATE_LIMIT`; enforce encryption key in production.
- Middleware: redact `/r/{token}` in `accessLog`; add HSTS and tighten CSP on
  public pages.
- Tests: token hash/lookup; single-use under two concurrent POSTs (one 200, one
  410); expiry/revoke/uniform errors; validation + cleaning table-driven cases;
  promotion transaction leaves `unverified`; audit written; access log has no
  raw token; PII sealed at rest in Postgres integration test.
