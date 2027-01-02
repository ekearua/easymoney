# Interswitch API Calls (Non-KYC/KYB) — Per Process (Technical)

## Scope and Notes

| Item | Details |
|---|---|
| **In scope** | Interswitch/Quickteller API calls used by this codebase for payments, collections, wallets, transfers/payouts, refunds, VTU/data, and related verification/reconciliation flows. |
| **Excluded** | KYC/KYB calls (identity verification, screening/sanctions/PEP, CAC/corporate registry, FIRS/tax ID, and related adapters in `internal/providers/interswitch/kyc.go`). |
| **Source of truth** | Current implementation in `internal/providers/interswitch/*` and call sites in `internal/app/*` and `internal/service/*` (including recent alignment changes). Environment/config can affect hosts and behavior. |
| **Security** | No secrets are included. Wallet/customer PINs and sensitive credentials are transmitted only in required secure provider requests and must not be logged, stored, or exposed in chat/UI. |

---

## Cross-cutting: OAuth Access Tokens

Two OAuth clients are used because payment collections and Quickteller services are provisioned with different credentials:

- **Payment collections** (`INTERSWITCH_QUICKTELLER_CLIENT_ID/SECRET`): virtual accounts, standing VAs, merchant/customer wallets, refunds, and card requery legacy auth. Token URL defaults per mode or can be overridden with `INTERSWITCH_PAYMENT_TOKEN_URL`.
- **Quickteller services** (`INTERSWITCH_CLIENT_ID/SECRET`): transfers, name enquiry, transaction query, Payouts API, and VTU/bills. Token URL defaults per mode or can be overridden with `INTERSWITCH_TOKEN_URL`.

Used by Bearer-authenticated direct API calls. A `401` triggers one refresh/retry per client.

| Field | Details |
|---|---|
| **Call** | Acquire OAuth access token |
| **Process / Trigger** | On-demand when `TokenManager.AccessToken` is needed; token cached and refreshed before expiry (~5-minute safety margin). |
| **Method / Endpoint** | `POST {tokenBaseURL}/passport/oauth/token` |
| **Host / Base URL** | Derived: sandbox API host uses `https://passport-sandbox.interswitchng.com`; otherwise `{baseURL}/passport/oauth/token` unless overridden (`INTERSWITCH_PAYMENT_TOKEN_URL` for payment collections, `INTERSWITCH_TOKEN_URL` for Quickteller services). |
| **Authentication / Headers** | HTTP Basic `Authorization: Basic base64(client_id:client_secret)`; `Content-Type: application/x-www-form-urlencoded`. |
| **Key Request** | Form fields: `grant_type=client_credentials`, `scope=profile`. |
| **Key Response** | `access_token`, `token_type`, `expires_in`, `merchant_code`, `terminalId`, `env`. Terminal ID (token/config fallback) may be used by authorized calls. |
| **Outcome / Notes** | Successful token is reused for authorized requests; invalid/missing credentials or endpoint failures return errors. |
| **Code** | `internal/providers/interswitch/token.go` (`TokenManager`, `AccessToken`, `refresh`), `client.go` (`New`, `doAuthorized*`, `terminalID`). |

---

## 1. Card Checkout and Payment Verification

### 1.1 Initialize Checkout (Platform-side, No Direct Interswitch API Call)

| Field | Details |
|---|---|
| **Call** | Initialize card checkout session / render hosted payment page config |
| **Process / Trigger** | Start a card checkout/payment session for a customer. |
| **Method / Endpoint** | No outbound Interswitch HTTP API call at initialization. Platform returns/serves checkout page URL (e.g. `/checkout/interswitch/{reference}`). |
| **Host / Base URL** | Checkout host defaults (mode-derived, overridable): TEST `https://newwebpay-sandbox.interswitchng.com`, LIVE `https://newwebpay.interswitchng.com`. Hosted Fields SDK defaults: TEST `https://hostedifelds.qa.interswitchng.com/sdk.js`, LIVE `https://hostedfields.interswitchng.com/sdk.js`. |
| **Authentication / Headers** | N/A for server-to-Interswitch API at this step (browser loads SDK / submits checkout form as configured). |
| **Key Request** | Hosted Fields SDK config includes `paymentParameters` (merchant/pay item/reference/amount/currency/redirect, etc.) and `fields` (`cardNumber`, `expirationDate`, `cvv`, `pin`, `otp`). Legacy Web Checkout form posts to `{checkoutBaseURL}/collections/w/pay` with `merchant_code`, `pay_item_id`, `txn_ref`, `amount`, `currency` (`566`), customer/site redirect fields. |
| **Key Response** | Platform-generated checkout page/configuration; card data is captured in Interswitch-hosted secure fields/iframe flow. |
| **Outcome / Notes** | Initialization prepares checkout; payment outcome is confirmed only via authoritative verification/requery flows below. |
| **Code** | `internal/providers/interswitch/client.go` (`Initialize`, `PayPageURL`, `NewPayPage`), `page.go` (`HostedFieldsSDKURL`, `NewHostedFieldsPage`), `internal/app/checkout.go`, `internal/service/payments.go`. |

<br>

### 1.2 Authoritative Transaction Requery / Verification

| Field | Details |
|---|---|
| **Call** | Requery/verify transaction status |
| **Process / Trigger** | Confirm payment outcome on customer return/callback, webhook signal, reconciliation, and other verification paths before treating a payment as successful. |
| **Method / Endpoint** | `GET {baseURL}/collections/api/v1/gettransaction.json?merchantcode={merchantCode}&transactionreference={reference}&amount={amountKobo}` |
| **Host / Base URL** | API/requery host `baseURL` (`INTERSWITCH_BASE_URL`). |
| **Authentication / Headers** | Legacy **InterswitchAuth** (HMAC-SHA1): `Authorization: InterswitchAuth base64(clientID)`, `Timestamp`, `Nonce`, `Signature` (base64 HMAC-SHA1 over `METHOD&urlencoded(endpoint)&timestamp&nonce&clientID&secret`), `SignatureMethod: SHA1`, `Content-Type: application/json`. |
| **Key Request** | Query params: `merchantcode`, `transactionreference`, `amount` (minor units; required for requery). |
| **Key Response** | `Amount`, `MerchantReference`, `PaymentReference`, `RetrievalReferenceNumber`, `TransactionDate`, `ResponseCode`, `ResponseDescription`, `CardNumber`, `AccountNumber` (as returned). |
| **Outcome / Notes** | Normalized to provider-neutral status/message (`success` / `pending` / `failed` / `abandoned`) via `interswitchStatus` (e.g. `00/10/11` success; pending/intermediate codes pending; cancellations abandoned; known/terminal declines failed). Returned as `ports.Verification`. |
| **Code** | `internal/providers/interswitch/client.go` (`Verify`, `newRequeryRequest`, `applyInterswitchAuthHeaders`, `interswitchSignature`, `interswitchStatus`), `internal/service/payments.go`, `internal/app/checkout.go`, `internal/app/webhooks.go`. |

<br>

### 1.3 Inbound Webhook Validation (Receiver, Triggers Requery)

| Field | Details |
|---|---|
| **Call** | Validate inbound Interswitch webhook notification (no outbound Interswitch API call) |
| **Process / Trigger** | Receive gateway notification as a signal; platform validates authenticity then performs authoritative requery (1.2). |
| **Method / Endpoint** | Inbound to platform: e.g. `POST /webhooks/interswitch` (deployment-configured). |
| **Host / Base URL** | Platform webhook endpoint (inbound). |
| **Authentication / Headers** | `X-Interswitch-Signature` required; verified as HMAC-SHA512 over raw request body using configured webhook secret. |
| **Key Request** | Webhook payload parsed for event/reference identifiers (e.g. `event`, `uuid`, `timestamp`, `data.merchantReference`, etc.). |
| **Key Response** | Internal normalized webhook event/reference; downstream processing triggers requery-based confirmation. |
| **Outcome / Notes** | Webhook is not treated as sole authority; invalid/missing signature is rejected. |
| **Code** | `internal/providers/interswitch/client.go` (`ValidateWebhook`), `internal/app/webhooks.go`. |

<br>

### 1.4 Gateway/Host Health Check (Operational)

| Field | Details |
|---|---|
| **Call** | Gateway reachability check |
| **Process / Trigger** | Operational health/reachability check when invoked. |
| **Method / Endpoint** | `GET {baseURL}/` |
| **Host / Base URL** | API host `baseURL`. |
| **Authentication / Headers** | None (plain GET). |
| **Key Request** | Empty request. |
| **Key Response** | HTTP transport response (body not semantically interpreted beyond request success/close). |
| **Outcome / Notes** | Indicates basic reachability/transport success or error. |
| **Code** | `internal/providers/interswitch/client.go` (`Health`). |

---

## 2. Bank Transfer Collection — Dynamic Virtual Account (Per Payment)

### 2.1 Generate Dynamic Virtual Account

| Field | Details |
|---|---|
| **Call** | Create one-time dynamic virtual account for payment collection |
| **Process / Trigger** | Generate a per-payment virtual account so a customer can pay by bank transfer within a validity window. |
| **Method / Endpoint** | `POST {virtualAccountBaseURL}/paymentgateway/api/v1/virtualaccounts/transaction` |
| **Host / Base URL** | Dynamic virtual-account host `virtualAccountBaseURL`: TEST defaults to `https://sandbox.interswitchng.com`; LIVE defaults to `https://api.interswitchng.com`. `INTERSWITCH_VIRTUAL_ACCOUNT_BASE_URL` overrides the mode default. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `merchantCode`, `payableCode`, `currencyCode` (`566`/NGN), `amount` (string, minor units), `accountName`, `transactionReference`. |
| **Key Response** | `accountNumber`, `accountName`, `bankName`, `amount`, `transactionReference`, `responseCode`, `validityPeriodMins`. |
| **Outcome / Notes** | `Z0` creates the virtual-account instruction; it is not evidence that funds have arrived. The app persists the returned account/reference and displays it to the customer. |
| **Code** | `internal/providers/interswitch/dva.go` (`Transfer`), `oauth.go` (`doAuthorizedOn`), `internal/service/payments.go`, app transfer flows. |

<br>

### 2.2 Confirm payment into the dynamic virtual account

| Field | Details |
|---|---|
| **Call** | Confirm dynamic-transfer status by merchant and transaction reference |
| **Process / Trigger** | Called on a payment return, webhook signal, or scheduled payment reconciliation for a bank-transfer DVA. The signal itself is not authoritative. |
| **Method / Endpoint** | `GET {virtualAccountBaseURL}/paymentgateway/api/v1/virtualaccounts/transaction?merchantCode={merchantCode}&transactionReference={transactionReference}` |
| **Host / Base URL** | Same mode-derived/overridable `virtualAccountBaseURL` as 2.1 (TEST sandbox host; LIVE `https://api.interswitchng.com`). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query params `merchantCode` and `transactionReference` (the payment's stored provider reference). |
| **Key Response** | `responseCode`, `responseDescription`, `transactionReference`, `channelTransactionReference`, `amount`, `remittanceAmount`, `customerName`. |
| **Outcome / Notes** | `00` is confirmed success; `Z0` and unknown responses remain pending. The reference must match. Amount/currency are validated before the payment can succeed. Bank-transfer status checks use this endpoint; card payment checks continue to use `gettransaction.json`. |
| **Code** | `internal/providers/interswitch/dva.go` (`VerifyDynamicTransfer`), `internal/service/payments.go` (`VerifyAndApply`), store payment reconciliation. |

---

## 3. Standing Virtual Account Provisioning and Linked-Credit Confirmation

### 3.1 Reserve / Provision Standing Virtual Account

| Field | Details |
|---|---|
| **Call** | Reserve standing virtual account |
| **Process / Trigger** | Provision/reuse a long-lived virtual account for a customer/wallet holder to receive bank-transfer credits. |
| **Method / Endpoint** | `POST {baseURL}/paymentgateway/api/v1/standva/transaction` |
| **Host / Base URL** | API host `baseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `merchantCode`, `payableCode`, `currencyCode` (`566`), `accountName`, `transactionReference`. |
| **Key Response** | `accountNumber`, `accountName`, `bankName`, `transactionReference`, `responseCode`. |
| **Outcome / Notes** | Returned account details are stored/used for future credits as applicable; missing account number or provider errors fail the request. |
| **Code** | `internal/providers/interswitch/standva.go` (`ReserveStandingAccount`). |

<br>

### 3.2 Confirm Linked VA Credit via Wallet Transaction Lookup

| Field | Details |
|---|---|
| **Call** | Lookup wallet transaction by reference (credit confirmation/reconciliation) |
| **Process / Trigger** | In provider-wallet mode, confirm a linked bank-transfer credit before mirroring into local ledger; unresolved/not-found outcomes remain pending for reconciliation. |
| **Method / Endpoint** | `GET {walletBaseURL}/api/v1/transaction/?merchantCode={merchantCode}&reference={reference}` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL` (default `https://merchant-wallet.k8.isw.la/merchant-wallet`, overridable). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query params: `merchantCode`, `reference`. |
| **Key Response** | Transaction record(s) matched by reference/payment reference; fields used include reference, response code, direction, amount, currency, wallet record ID, reversed flag. |
| **Outcome / Notes** | Treated as confirmed credit only when provider indicates a successful, non-reversed CREDIT matching expected wallet/reference/amount/currency per app logic; otherwise pending/reconcilable. |
| **Code** | `internal/providers/interswitch/wallets.go` (`CustomerWalletTransaction`, `MerchantWalletTransactionByReference`), `internal/app/interswitch_wallet_credits.go`, reconciliation flows. |

---

## 4. Merchant/Customer Wallet Provisioning and Reads

### 4.1 Create Merchant/Customer Wallet

| Field | Details |
|---|---|
| **Call** | Create wallet and linked virtual account |
| **Process / Trigger** | Provision an Interswitch wallet for a customer during wallet enablement/provisioning. |
| **Method / Endpoint** | `POST {walletBaseURL}/api/v1/wallet` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `name`, `merchantCode`, `status` (default `ACTIVE`), `mobileNo`, `provider`, `firstName`, `pin` (4 digits, provider-only), `email`. |
| **Key Response** | Wallet object (`id`, `walletId`, `provider`, `currencyCode`, `merchantCode`, `status`, `walletCreationStatus`) and linked `virtualAccount` details (account number/name/bank/code/payable code as returned). |
| **Outcome / Notes** | Missing wallet ID or provider error yields failure/unknown outcome per implementation safeguards (provider error bodies are not exposed in a way that leaks sensitive inputs). |
| **Code** | `internal/providers/interswitch/wallets.go` (`CreateMerchantWallet`), app wallet provisioning flows (e.g. `internal/app/interswitch_wallets.go`). |

<br>

### 4.2 Get Wallet Details

| Field | Details |
|---|---|
| **Call** | Fetch wallet details/status |
| **Process / Trigger** | Retrieve current provider wallet identity/status (without PIN). |
| **Method / Endpoint** | `GET {walletBaseURL}/api/v1/wallet/details/{merchantCode}?walletId={walletId}` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Path: `merchantCode`; query: `walletId`. |
| **Key Response** | Wallet identity/status and linked virtual account fields (as returned by provider). |
| **Outcome / Notes** | Provider response used for wallet state visibility/validation; errors returned on request failure. |
| **Code** | `internal/providers/interswitch/wallets.go` (`MerchantWalletDetails`). |

<br>

### 4.3 Get Wallet Balance (Provider-Authoritative)

| Field | Details |
|---|---|
| **Call** | Fetch wallet balance |
| **Process / Trigger** | Retrieve available/ledger balance for provider-balance-dependent operations, gating, or display paths. |
| **Method / Endpoint** | `GET {walletBaseURL}/api/v1/wallet/balance/{merchantCode}?walletId={walletId}` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Path: `merchantCode`; query: `walletId`. |
| **Key Response** | `responseCode`, `responseMessage`, `availableBalance`, `ledgerBalance`, `successful`. |
| **Outcome / Notes** | Adapted to provider-neutral balance (minor units/currency) only when provider confirms success; otherwise treated as unavailable/unconfirmed per implementation. |
| **Code** | `internal/providers/interswitch/wallets.go` (`MerchantWalletBalance`, `CustomerWalletBalance`). |

<br>

### 4.4 Lookup Wallet Transaction by Reference (Read/Reconciliation)

| Field | Details |
|---|---|
| **Call** | Lookup wallet transaction by stable reference |
| **Process / Trigger** | Reconcile ambiguous wallet debits/reversals or verify credits without repeating money movement. |
| **Method / Endpoint** | `GET {walletBaseURL}/api/v1/transaction/?merchantCode={merchantCode}&reference={reference}` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query params: `merchantCode`, `reference`. |
| **Key Response** | Matching transaction record(s): reference/payment reference, response/status indicators, direction, amount, currency, wallet record ID, reversed flag. |
| **Outcome / Notes** | Used for reconciliation and provider-confirmed state checks; not-found/ambiguous results are handled conservatively by calling flows. |
| **Code** | `internal/providers/interswitch/wallets.go` (`MerchantWalletTransactionByReference`, `CustomerWalletTransaction`), `internal/app/interswitch_wallet_operations.go`. |

---

## 5. Wallet-Funded Money Movement (Debit and Reversal)

### 5.1 Debit Customer Wallet (PIN-Authorized)

| Field | Details |
|---|---|
| **Call** | Debit provider wallet |
| **Process / Trigger** | Execute provider wallet debit for wallet-funded portions/flows (secure PIN flow) using a stable idempotency/reference. |
| **Method / Endpoint** | `POST {walletBaseURL}/api/v1/transaction/transact` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `walletId`, `amount` (string, minor units), `pin` (4 digits, never persisted/logged), `reference`, `transactionCode`, `narration`. |
| **Key Response** | `responseCode`, `responseMessage`/`responseDescription`, `reference`/`transactionReference`, `status`. |
| **Outcome / Notes** | Provider/network uncertainty is treated as unknown; callers must reconcile by reference and must not blindly retry money movement. PIN is never echoed in errors/logs. |
| **Code** | `internal/providers/interswitch/wallets.go` (`TransactMerchantWallet`, `DebitCustomerWallet`), `internal/service/payments.go`, app wallet operation handling. |

<br>

### 5.2 Reverse Wallet Transaction

| Field | Details |
|---|---|
| **Call** | Reverse provider wallet debit |
| **Process / Trigger** | Compensating reversal of a completed/confirmed wallet debit using a distinct reversal reference (auditable compensation path). |
| **Method / Endpoint** | `POST {walletBaseURL}/api/v1/transaction/reverse` |
| **Host / Base URL** | Merchant Wallet API `walletBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `walletId`, `reference` (original), `reversalReference` (new). |
| **Key Response** | Provider response/status indicating reversal outcome (adapter paths require confirmed reversal indicators such as response/status success values where applicable). |
| **Outcome / Notes** | Ambiguous outcomes are treated conservatively/unknown pending confirmation; reversals are reference-based and auditable. |
| **Code** | `internal/providers/interswitch/wallets.go` (`ReverseMerchantWalletTransaction`, `ReverseCustomerWallet`), app/service compensation/reconciliation logic. |

---

## 6. Transfers / Payouts (Quickteller Send Money v5) and Bank Rails

### 6.1 Get Funds-Transfer Bank Codes

| Field | Details |
|---|---|
| **Call** | Fetch bank directory for transfers |
| **Process / Trigger** | Retrieve supported bank list for destination selection, name enquiry, and payout flows. |
| **Method / Endpoint** | `GET {baseURL}/api/v2/quickteller/configuration/fundstransferbanks` |
| **Host / Base URL** | API host `baseURL` (legacy endpoint as implemented). |
| **Authentication / Headers** | Legacy **InterswitchAuth** (HMAC-SHA1): `Authorization`, `Timestamp`, `Nonce`, `Signature`, `SignatureMethod: SHA1`; `accept: application/json`; `TerminalID` when available. |
| **Key Request** | No request body. |
| **Key Response** | `{ "banks": [ { "id", "cbnCode", "bankName", "bankCode" }, ... ] }`. |
| **Outcome / Notes** | Returns bank directory or request/decode error. |
| **Code** | `internal/providers/interswitch/payout.go` (`GetBankCodes`). |

<br>

### 6.2 Name Enquiry (Destination Account Validation)

| Field | Details |
|---|---|
| **Call** | Validate destination account / resolve account name |
| **Process / Trigger** | Confirm destination account details before transfer/payout dispatch. |
| **Method / Endpoint** | `POST {transferBaseURL}/Transactions/DoAccountNameInquiry` |
| **Host / Base URL** | Quickteller v5 transfer host `transferBaseURL` (TEST default `https://qa.interswitchng.com/quicktellerservice/api/v5`, LIVE default `https://interswitchng.com/quicktellerservice/api/v5`, overridable). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `accept: application/json`; `TerminalID`; request headers `accountid` and `bankcode`. |
| **Key Request** | Account number and bank code supplied in headers (`accountid`, `bankcode`); empty body. |
| **Key Response** | `AccountName`, `ResponseCode`, `ResponseCodeGrouping`. |
| **Outcome / Notes** | Success requires valid/successful response and resolved account name; otherwise treated as enquiry failure. |
| **Code** | `internal/providers/interswitch/payout.go` (`NameEnquiry`), `internal/service/wallet_payouts.go`, `internal/service/bulk_approval.go`. |

<br>

### 6.3 Initiate Transfer (Payout / Funds Transfer)

| Field | Details |
|---|---|
| **Call** | Initiate NIP/funds transfer |
| **Process / Trigger** | Dispatch payout/transfer using a stable transfer reference as idempotency key. |
| **Method / Endpoint** | `POST {transferBaseURL}/transactions/TransferFunds` |
| **Host / Base URL** | Quickteller v5 transfer host `transferBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `transferCode`, `mac` (SHA-512 canonical hash), `termination` (amount/account receivable/entity/currency/method/country), `sender`, `initiatingEntityCode` (default `PBL`), `initiation` (amount/currency/method/channel), `beneficiary`. |
| **Key Response** | `ResponseCode`, `ResponseCodeGrouping`, `TransactionReference`, `TransferCode`, `TransactionDate`, etc. |
| **Outcome / Notes** | `90000` treated as succeeded; `70120` treated as pending/ambiguous (`ErrPayoutPending`); other codes mapped to failed/declined outcomes per implementation. |
| **Code** | `internal/providers/interswitch/payout.go` (`Payout`, `sendMoneyMAC`), payout/settlement/cash-out services. |

<br>

### 6.4 Query Transfer Status and Reconcile Payout

| Field | Details |
|---|---|
| **Call** | Query transfer/transaction status |
| **Process / Trigger** | Query payout/transfer outcome by request/transfer reference for status checks and reconciliation. |
| **Method / Endpoint** | `GET {transferBaseURL}/Transactions?requestRef={requestRef}` |
| **Host / Base URL** | Quickteller v5 transfer host `transferBaseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query param: `requestRef`. |
| **Key Response** | `requestReference`, `status`, `transactionRef`, `transactionResponseCode`, `amount`, `currencyCode` (normalized). |
| **Outcome / Notes** | Normalized to reconciliation states: succeeded (`completed/success` or `90000`), failed (failed/declined/rejected/reversed/cancelled), pending, or unknown. Used to avoid unsafe assumptions on ambiguous outcomes. |
| **Code** | `internal/providers/interswitch/payout.go` (`QueryTransaction`, `ReconcilePayout`, `normalizeTransferStatus`), payout reconciliation/service flows. |

---

## 7. Refunds (Payment Gateway Refund APIs)

### 7.1 Create Refund

| Field | Details |
|---|---|
| **Call** | Create refund request |
| **Process / Trigger** | Submit full/partial refund for a parent payment (subject to service-layer approval/orchestration as applicable). |
| **Method / Endpoint** | `POST {baseURL}/paymentgateway/api/v1/refunds` |
| **Host / Base URL** | API host `baseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | `amount` (minor units), `refundReference` (generated, e.g. `XGREF-*`), `refundType` (`FULL`/`PARTIAL`), `parentPaymentId`. |
| **Key Response** | `responseCode`, `responseDescription`, `refundReference`. |
| **Outcome / Notes** | Interpreted as succeeded/accepted or failed based on response/reference and known success indicators; message captured when provided. |
| **Code** | `internal/providers/interswitch/refund.go` (`Refund`), `internal/service/refunds.go`. |

<br>

### 7.2 Query Refund by Reference

| Field | Details |
|---|---|
| **Call** | Query refund by reference |
| **Process / Trigger** | Fetch provider-confirmed refund details/status by `refundReference`. |
| **Method / Endpoint** | `GET {baseURL}/paymentgateway/api/v1/refunds?refundReference={refundReference}` |
| **Host / Base URL** | API host `baseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query param: `refundReference`. |
| **Key Response** | Refund record fields (e.g. `id`, `refundReference`, `parentPaymentId`, `refundType`, `refundAmount`, `refundStatus`, created/processed dates, transaction/response references, reason). |
| **Outcome / Notes** | HTTP 200 with empty/null/empty object/array body is treated as not found (`found=false`) per implementation. |
| **Code** | `internal/providers/interswitch/refund.go` (`QueryRefund`), `oauth.go` (`doAuthorizedRaw`). |

<br>

### 7.3 List Refunds

| Field | Details |
|---|---|
| **Call** | List refunds (paginated) |
| **Process / Trigger** | Retrieve refund records for reporting/reconciliation/admin views. |
| **Method / Endpoint** | `GET {baseURL}/paymentgateway/api/v1/refunds` (optional query params) |
| **Host / Base URL** | API host `baseURL`. |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Optional query params: `merchantCode`, `pageNum`, `pageSize`, `startDate`, `endDate`. |
| **Key Response** | `{ "count": <n>, "content": [ <refund records> ... ] }`. |
| **Outcome / Notes** | Returns paginated refund list or request/decode error. |
| **Code** | `internal/providers/interswitch/refund.go` (`ListRefunds`). |

---

## 8. VTU / Airtime & Data (Quickteller Service v5)

VTU calls use Quickteller v5 base resolution (`vtuBaseURL()` / transfer base) and OAuth Bearer auth. The app selects this rail with `DATA_PROVIDER=interswitch`. The service validates a customer and provider plan before starting payment; fixed-price data plans are imported by the explicit `sync-interswitch-data-plans` command. Dynamic-amount items are not exposed as fixed bundles.

### 8.1 Validate customer before payment

| Field | Details |
|---|---|
| **Call** | Validate customer identifier for a biller payment code |
| **Process / Trigger** | Called while creating a data order, before a payment is started. A non-confirmed response blocks order creation. |
| **Method / Endpoint** | `POST {vtuBaseURL}/Transactions/validatecustomers` |
| **Host / Base URL** | Quickteller v5 host (transfer/VTU base). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header from the OAuth token or configured fallback. The same resolved terminal is included in the request body. |
| **Key Request** | `customers: [{ PaymentCode, CustomerId }]`, plus body `TerminalId`. `CustomerId` is normalized to Nigerian international digits. |
| **Key Response** | Top-level `ResponseCode`, `ResponseDescription`, `ResponseCodeGrouping`. Only `ResponseCode=90000` with `ResponseCodeGrouping=SUCCESSFUL` passes. |
| **Outcome / Notes** | Request/response errors and all unrecognized outcomes fail closed before payment initiation. The collection/UAT sample returned 401/417 in earlier attempts, so a successful provider UAT case is still a production gate. |
| **Code** | `internal/providers/interswitch/vtu.go` (`ValidateDataCustomer`), called by `internal/service/data.go` (`CreateOrder`). |

<br>

### 8.2 Purchase / Recharge (Fulfil Airtime/Data)

| Field | Details |
|---|---|
| **Call** | Submit VTU recharge/purchase |
| **Process / Trigger** | Purchase airtime/data bundle using a Quickteller payment code and stable request reference. |
| **Method / Endpoint** | `POST {vtuBaseURL}/Transactions/` |
| **Host / Base URL** | Quickteller v5 host (transfer/VTU base). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Headers: `TerminalId`. JSON: `paymentCode` (Quickteller `PaymentCode`), `customerId`, `customerMobile` (normalized international phone), optional `customerEmail`, `amount` (minor units string), `requestReference` (persisted 12-digit numeric reference: configured 4-digit prefix plus 8-digit database-sequence suffix). `requestReference` is persisted before this POST and reused for reconciliation. |
| **Key Response** | `TransactionRef`/`transactionRef`, `ApprovedAmount`, `ResponseCode`, `ResponseDescription`, `ResponseCodeGrouping`. |
| **Outcome / Notes** | Explicit success/failure responses are mapped to terminal outcomes; processing, known intermediate codes, unknown response codes, and transport ambiguity remain pending. An ambiguous POST is never repeated; it is reconciled by `requestReference`. |
| **Code** | `internal/providers/interswitch/vtu.go` (`FulfilData`), `internal/service/data.go` (`ProcessFulfilments`), `internal/store/store_data.go` (write-ahead reference/state). |

<br>

### 8.3 Query / Reconcile VTU Transaction Status

| Field | Details |
|---|---|
| **Call** | Query VTU transaction status |
| **Process / Trigger** | Query a pending/ambiguous recharge by its persisted request reference. This is the only automatic follow-up after a submission may have reached Interswitch. |
| **Method / Endpoint** | `GET {vtuBaseURL}/Transactions?requestRef={requestReference}` |
| **Host / Base URL** | Quickteller v5 host (transfer/VTU base). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query param: `requestRef`. |
| **Key Response** | `amount`, `customer`, `customerMobile`, `requestReference`/`requestRef`, `status`, `transactionRef`, `transactionResponseCode`, `ResponseCode`, `ResponseDescription`, `ResponseCodeGrouping`. |
| **Outcome / Notes** | `Complete`/`Completed` and explicit success codes map to fulfilled; explicit failure statuses/groups map to failed; pending, unknown, and not-yet-confirmed responses stay pending. Reconciliation uses exponential delay (15 seconds up to 15 minutes); after 12 inconclusive checks the order enters `reconciliation_required` for operator review. Stale claimed requests are queried by reference, never resubmitted. |
| **Code** | `internal/providers/interswitch/vtu.go` (`CheckDataStatus`, `normalizeVTUQueryResult`), `internal/service/data.go`, `internal/store/store_data.go`. |

<br>

### 8.4 Discovery — List VTU Categories

| Field | Details |
|---|---|
| **Call** | List service categories |
| **Process / Trigger** | Discover VTU service categories (e.g. Mobile/Recharge). |
| **Method / Endpoint** | `GET {vtuBaseURL}/services/categories` |
| **Host / Base URL** | Quickteller v5 host (transfer/VTU base). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | No request body. |
| **Key Response** | `BillerCategories[]` (`Id`, `Name`, `Description`), response codes/grouping. |
| **Outcome / Notes** | Used for catalog/discovery; returns categories or request error. |
| **Code** | `internal/providers/interswitch/vtu.go` (`GetVTUCategories`). |

<br>

### 8.5 Discovery — List Billers / Services in Category

| Field | Details |
|---|---|
| **Call** | List billers/services for category |
| **Process / Trigger** | Discover billers/telcos within a VTU category. |
| **Method / Endpoint** | `GET {vtuBaseURL}/services?categoryId={categoryID}` |
| **Host / Base URL** | Quickteller v5 host (transfer/VTU base). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query param: `categoryId`. |
| **Key Response** | `BillerList` category/biller entries with IDs, names, network/product/currency/amount metadata as provided. |
| **Outcome / Notes** | Returns billers for selected/matched category or empty result depending on response. |
| **Code** | `internal/providers/interswitch/vtu.go` (`GetVTUBillers`). |

<br>

### 8.6 Discovery — List Payment Items / Options (Payment Codes)

| Field | Details |
|---|---|
| **Call** | List payment items/options for biller service |
| **Process / Trigger** | Discover payment bundles/options and obtain `PaymentCode` required for recharge requests. |
| **Method / Endpoint** | `GET {vtuBaseURL}/services/options?serviceid={serviceID}` |
| **Host / Base URL** | Quickteller v5 host (transfer/VTU base). |
| **Authentication / Headers** | OAuth Bearer token; `Content-Type: application/json`; `TerminalId` header when available. |
| **Key Request** | Query param: `serviceid`. |
| **Key Response** | `PaymentItems[]` including `PaymentCode`, amount/fixed flags, currency, biller/service identifiers, item metadata. |
| **Outcome / Notes** | The sync command uses explicit network-to-service-ID mappings, verifies the service under Mobile/Recharge, and stores fixed-price NGN items with their PaymentCodes. Dynamic-price items are skipped because the current order UI sells priced bundles only. `INTERSWITCH_VTU_ITEM_AMOUNT_UNIT` must be explicitly set to the provider-confirmed `minor` or `major` unit before sync or production enablement. |
| **Code** | `internal/providers/interswitch/vtu.go` (`GetVTUPaymentItems`). |

<br>

### 8.7 Refresh the local Interswitch catalog (operator command; no direct customer API)

| Field | Details |
|---|---|
| **Call** | Synchronize fixed-price provider items into the sellable catalog |
| **Process / Trigger** | Operator runs `sync-interswitch-data-plans` after configuring `INTERSWITCH_VTU_SERVICE_IDS` (e.g. `MTN=4444`) and verifying the catalog amount unit. |
| **Method / Endpoint** | Uses discovery calls 8.4–8.6: category → billers by category → payment items per explicitly mapped service ID. |
| **Host / Base URL** | Quickteller v5 host (`transferBaseURL`). |
| **Authentication / Headers** | OAuth Bearer token and `TerminalId`. |
| **Key Request** | No money-moving request. Service ID mapping is operator-provided and not guessed from biller names. |
| **Key Response** | Payment item `PaymentCode`, name, fixed-price flag, amount and currency. |
| **Outcome / Notes** | All network snapshots are fetched and validated before one transactional replacement. Unmapped networks are deactivated to prevent stale VTPass/simulated SKUs being sold through Interswitch. |
| **Code** | `internal/app/interswitch_vtu_catalog.go`, `internal/store/store_data.go` (`ReplaceDataPlansFromProvider`). |

---

## Appendix A — Host / Base URL Summary

| Purpose | Config / Field | Typical / Default Behavior (per implementation) |
|---|---|---|
| API/requery and payment gateway APIs (card requery, refunds, standing VA, legacy-signed endpoints) | `baseURL` (`INTERSWITCH_BASE_URL`) | Must point to the correct API/requery host for the environment. |
| Dynamic virtual-account collection and status confirmation | `virtualAccountBaseURL` (`INTERSWITCH_VIRTUAL_ACCOUNT_BASE_URL`) | TEST default: `https://sandbox.interswitchng.com`; LIVE default: `https://api.interswitchng.com`; explicit override available. |
| Hosted checkout page (Web Checkout form action) | `checkoutBaseURL` / mode-derived | TEST: `https://newwebpay-sandbox.interswitchng.com`; LIVE: `https://newwebpay.interswitchng.com`. |
| Quickteller v5 (transfers, name enquiry, tx query, VTU) | `transferBaseURL` / mode-derived | TEST: `https://qa.interswitchng.com/quicktellerservice/api/v5`; LIVE: `https://interswitchng.com/quicktellerservice/api/v5`. |
| OAuth token | `tokenURL` / `paymentTokenURL` | Sandbox API host -> `https://passport-sandbox.interswitchng.com/passport/oauth/token`; else `{baseURL}/passport/oauth/token` unless overridden per credential set. |
| Merchant Wallet API | `walletBaseURL` | Default `https://merchant-wallet.k8.isw.la/merchant-wallet` unless overridden. |
| Hosted Fields SDK (browser) | `HostedFieldsSDKURL` / mode-derived | TEST: `https://hostedifelds.qa.interswitchng.com/sdk.js`; LIVE: `https://hostedfields.interswitchng.com/sdk.js`. |

## Appendix B — Authentication Schemes

| Scheme | Where Used | Details |
|---|---|---|
| **OAuth Bearer (payment collections)** | Direct JSON APIs on `baseURL`, `virtualAccountBaseURL`, `walletBaseURL` (refunds, DVA, standing VA, wallets) | `Authorization: Bearer <access_token>` from `POST /passport/oauth/token`, using `INTERSWITCH_QUICKTELLER_CLIENT_ID/SECRET`, with token cache/refresh and `401` retry. |
| **OAuth Bearer (Quickteller services)** | Quickteller v5 APIs on `transferBaseURL`, plus Payouts API | `Authorization: Bearer <access_token>` from `POST /passport/oauth/token`, using `INTERSWITCH_CLIENT_ID/SECRET`, with token cache/refresh and `401` retry. |
| **Legacy InterswitchAuth (HMAC-SHA1)** | Transaction requery (`gettransaction.json`), bank-codes directory | `Authorization: InterswitchAuth base64(clientID)`, `Timestamp`, `Nonce`, `Signature`, `SignatureMethod: SHA1`. |
| **Inbound Webhook Signature (HMAC-SHA512)** | Platform webhook receiver | `X-Interswitch-Signature` = HMAC-SHA512(raw body, webhook secret), hex-encoded; validated before trust/processing. |

## Appendix C — Primary Implementation Files (Non-KYC/KYB)

| Area | Files |
|---|---|
| Client/config, checkout/requery/webhook/health, legacy auth | `internal/providers/interswitch/client.go` |
| Hosted Fields page/config | `internal/providers/interswitch/page.go` |
| OAuth/token and authorized helpers | `internal/providers/interswitch/token.go`, `internal/providers/interswitch/oauth.go` |
| Dynamic and standing virtual accounts | `internal/providers/interswitch/dva.go`, `internal/providers/interswitch/standva.go` |
| Merchant/customer wallets (create/read/balance/tx/debit/reverse) | `internal/providers/interswitch/wallets.go` |
| Transfers/payouts, name enquiry, tx query/reconcile, bank codes | `internal/providers/interswitch/payout.go` |
| Refunds (create/query/list) | `internal/providers/interswitch/refund.go` |
| VTU recharge/query/discovery | `internal/providers/interswitch/vtu.go` |
| Excluded (KYC/KYB) | `internal/providers/interswitch/kyc.go` and related KYC/KYB flows |
