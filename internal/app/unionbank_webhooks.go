package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	unionbankprovider "whatsapp-payment-demo/internal/providers/unionbank"
	"whatsapp-payment-demo/internal/store"
)

const unionBankWebhookProvider = "unionbank"

// receiveUnionBankWebhook accepts Union Bank VAS payment notifications. The
// body is AES-CBC encrypted and carries no MAC: decrypting it proves only
// knowledge of the shared onboarding private key, never that the money moved.
// The notification is therefore recorded for dedup/audit only, and every
// settlement decision comes from a server-side status requery.
func (a *App) receiveUnionBankWebhook(w http.ResponseWriter, r *http.Request) {
	if a == nil || a.unionbank == nil {
		http.Error(w, "unionbank disabled", http.StatusNotFound)
		return
	}
	body, err := readBody(r, 1<<20)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	notification, decryptErr := a.unionbank.DecryptNotification(body)
	if decryptErr != nil {
		eventKey := unionBankWebhookProvider + ":invalid:" + digest(body)
		deliveryID, _, storeErr := a.store.RecordWebhook(r.Context(), unionBankWebhookProvider, eventKey, false, json.RawMessage(`{}`))
		if storeErr != nil {
			http.Error(w, "storage error", http.StatusServiceUnavailable)
			return
		}
		_ = a.store.CompleteWebhook(r.Context(), deliveryID, "rejected", "decrypt failed")
		a.logger.WarnContext(r.Context(), "unionbank webhook decrypt failed", "error", decryptErr)
		http.Error(w, "invalid notification", http.StatusBadRequest)
		return
	}
	externalReference := strings.TrimSpace(notification.Transaction.ExternalReference)
	eventKey := unionBankWebhookProvider + ":" + digest(body)
	if externalReference != "" {
		eventKey = unionBankWebhookProvider + ":" + externalReference
	}
	payload := unionBankWebhookPayload(notification)
	deliveryID, fresh, storeErr := a.store.RecordWebhook(r.Context(), unionBankWebhookProvider, eventKey, true, payload)
	if storeErr != nil {
		http.Error(w, "storage error", http.StatusServiceUnavailable)
		return
	}
	// Acknowledge receipt before the requery work so the bank does not retry a
	// notification we have already durably recorded.
	w.WriteHeader(http.StatusOK)
	if !fresh {
		return
	}
	status, reason := a.processUnionBankNotification(r.Context(), notification)
	if status != "" {
		_ = a.store.CompleteWebhook(context.Background(), deliveryID, status, reason)
	}
}

// unionBankWebhookPayload stores only normalized non-PII fields for audit and
// operator debugging; the decrypted notification and sender bank details are
// never persisted.
func unionBankWebhookPayload(notification unionbankprovider.Notification) json.RawMessage {
	payload, _ := json.Marshal(map[string]string{
		"external_reference": strings.TrimSpace(notification.Transaction.ExternalReference),
		"code":               strings.TrimSpace(notification.Code),
		"message":            strings.TrimSpace(notification.Message),
		"order_status":       strings.TrimSpace(notification.Order.Status),
		"amount":             strings.TrimSpace(notification.Order.Amount),
		"amount_paid":        strings.TrimSpace(notification.Order.AmountPaid),
		"currency":           strings.TrimSpace(notification.Order.Currency),
		"account_last4":      lastFourDigits(notification.Customer.Account.Number),
	})
	return payload
}

func lastFourDigits(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 4 {
		return strings.Repeat("*", len(value))
	}
	return value[len(value)-4:]
}

// processUnionBankNotification resolves the notified destination account to a
// payment-scoped dynamic VA or a standing account, then verifies server-side
// before applying value. It returns the webhook delivery processing status.
func (a *App) processUnionBankNotification(ctx context.Context, notification unionbankprovider.Notification) (string, string) {
	accountNumber := strings.TrimSpace(notification.Customer.Account.Number)
	externalReference := strings.TrimSpace(notification.Transaction.ExternalReference)
	if accountNumber == "" {
		a.logger.WarnContext(ctx, "unionbank webhook missing destination account", "external_reference", externalReference)
		return "ignored", "missing account number"
	}
	match, err := a.store.VirtualAccountInstructionByAccountNumber(ctx, unionBankWebhookProvider, accountNumber)
	if err == nil {
		if externalReference != "" {
			if setErr := a.store.SetVirtualAccountInstructionExternalReference(ctx, match.PaymentID, externalReference); setErr != nil {
				a.logger.WarnContext(ctx, "unionbank webhook store external reference failed", "payment_id", match.PaymentID, "error", setErr)
			}
		}
		payment, _, verifyErr := a.payments.VerifyAndApply(ctx, match.PaymentReference, "unionbank.webhook")
		if verifyErr != nil {
			a.logger.WarnContext(ctx, "unionbank webhook verify failed", "reference", match.PaymentReference, "error", verifyErr)
			return "failed", "verification failed"
		}
		a.logger.InfoContext(ctx, "unionbank webhook verified", "reference", match.PaymentReference, "status", payment.Status)
		a.maybeCompleteWebFlowForPayment(ctx, payment)
		return "delivered", ""
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		a.logger.WarnContext(ctx, "unionbank webhook instruction lookup failed", "error", err)
		return "failed", "instruction lookup failed"
	}

	account, err := a.store.StandingAccountByNumber(ctx, accountNumber)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.logger.WarnContext(ctx, "unionbank webhook unknown account", "account_last4", lastFourDigits(accountNumber), "external_reference", externalReference, "code", strings.TrimSpace(notification.Code))
			return "ignored", "unknown account"
		}
		a.logger.WarnContext(ctx, "unionbank webhook standing account lookup failed", "error", err)
		return "failed", "standing account lookup failed"
	}
	if !strings.EqualFold(strings.TrimSpace(account.Provider), unionBankWebhookProvider) {
		a.logger.WarnContext(ctx, "unionbank webhook account belongs to another provider", "provider", account.Provider, "account_last4", lastFourDigits(accountNumber))
		return "ignored", "account provider mismatch"
	}
	return a.processUnionBankStandingCredit(ctx, account, notification, externalReference)
}

// processUnionBankStandingCredit records a pending credit idempotently by the
// webhook session ID, requeries Union Bank status, and applies the credit only
// when the authoritative item is code "00" with matching account, currency,
// and amount. Anything unconfirmed stays pending for the reconciliation worker.
func (a *App) processUnionBankStandingCredit(ctx context.Context, account store.StandingAccount, notification unionbankprovider.Notification, externalReference string) (string, string) {
	if externalReference == "" {
		a.logger.WarnContext(ctx, "unionbank webhook missing external reference for standing credit", "account_last4", lastFourDigits(account.AccountNumber))
		return "ignored", "missing external reference"
	}
	currency := strings.ToUpper(strings.TrimSpace(notification.Order.Currency))
	if currency != "" && currency != "NGN" {
		a.logger.WarnContext(ctx, "unionbank webhook standing credit currency mismatch", "currency", currency)
		return "ignored", "currency mismatch"
	}
	amountRaw := strings.TrimSpace(notification.Order.AmountPaid)
	if amountRaw == "" {
		amountRaw = strings.TrimSpace(notification.Order.Amount)
	}
	amountKobo, parseErr := unionbankprovider.ParseAmountKobo(amountRaw)
	if parseErr != nil || amountKobo <= 0 {
		a.logger.WarnContext(ctx, "unionbank webhook standing credit invalid amount", "error", parseErr)
		return "ignored", "invalid amount"
	}
	if _, err := a.store.RecordStandingCredit(ctx, account.UserID, account.AccountNumber, externalReference, amountKobo); err != nil {
		a.logger.WarnContext(ctx, "unionbank standing credit record failed", "reference", externalReference, "error", err)
		return "failed", "standing credit record failed"
	}
	verified, err := a.verifyUnionBankStandingCredit(ctx, account, externalReference, amountKobo)
	if err != nil {
		a.logger.WarnContext(ctx, "unionbank standing credit verification failed", "reference", externalReference, "error", err)
		return "failed", "standing credit verification failed"
	}
	if !verified {
		a.logger.InfoContext(ctx, "unionbank standing credit pending verification", "reference", externalReference, "user", account.UserID)
		return "delivered", ""
	}
	applied, err := a.store.ApplyStandingCredit(ctx, account.UserID, externalReference, amountKobo, "Union Bank standing account bank transfer credit")
	if err != nil {
		a.logger.WarnContext(ctx, "unionbank standing credit apply failed", "reference", externalReference, "error", err)
		return "failed", "standing credit apply failed"
	}
	if applied {
		a.logger.InfoContext(ctx, "unionbank standing account credit applied", "reference", externalReference, "user", account.UserID, "amount_kobo", amountKobo)
		a.monitorStandingCredit(ctx, account.UserID, externalReference, amountKobo)
	}
	return "delivered", ""
}

// verifyUnionBankStandingCredit confirms a standing-account credit against
// Union Bank's status API. It queries by the webhook session ID first and
// falls back to the account-number listing for pagination, then requires the
// item code to be exactly "00" with matching destination account, currency,
// and amount.
func (a *App) verifyUnionBankStandingCredit(ctx context.Context, account store.StandingAccount, externalReference string, amountKobo int64) (bool, error) {
	externalReference = strings.TrimSpace(externalReference)
	if a == nil || a.unionbank == nil || externalReference == "" || amountKobo <= 0 {
		return false, nil
	}
	page, err := a.unionbank.QueryTransactions(ctx, unionbankprovider.TransactionQuery{ExternalReference: externalReference})
	if err != nil && !errors.Is(err, unionbankprovider.ErrNotFound) {
		return false, err
	}
	queriedByExternal := true
	items := page.Transactions
	if errors.Is(err, unionbankprovider.ErrNotFound) || len(items) == 0 {
		queriedByExternal = false
		fallback, fallbackErr := a.unionbank.QueryTransactions(ctx, unionbankprovider.TransactionQuery{AccountNumber: account.AccountNumber})
		if fallbackErr != nil && !errors.Is(fallbackErr, unionbankprovider.ErrNotFound) {
			return false, fallbackErr
		}
		items = fallback.Transactions
	}
	for _, item := range items {
		itemExternal := strings.TrimSpace(item.ExternalReference)
		if itemExternal != externalReference {
			// A status response queried by session ID may omit the echoing
			// field; once we fall back to the account listing the session ID
			// is the only reliable way to pick the matching transaction.
			if queriedByExternal && itemExternal == "" {
				// accept below
			} else {
				continue
			}
		}
		if strings.TrimSpace(item.AccountNumber) != strings.TrimSpace(account.AccountNumber) {
			continue
		}
		if strings.TrimSpace(item.Code) != "00" {
			return false, nil
		}
		if err := unionbankprovider.ValidateTransaction(item, account.AccountNumber, "NGN", amountKobo); err != nil {
			a.logger.WarnContext(ctx, "unionbank standing credit verification mismatch", "account_last4", lastFourDigits(account.AccountNumber), "error", err)
			return false, nil
		}
		return true, nil
	}
	return false, nil
}
