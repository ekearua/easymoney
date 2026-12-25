package unionbank

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"whatsapp-payment-demo/internal/ports"
)

var (
	_ ports.PaymentGateway          = (*Client)(nil)
	_ ports.TransferGateway         = (*Client)(nil)
	_ ports.DynamicTransferVerifier = (*Client)(nil)
)

// Initialize is unsupported: Union Bank VAS does not host card checkout.
func (c *Client) Initialize(context.Context, ports.InitializePayment) (ports.Checkout, error) {
	return ports.Checkout{}, fmt.Errorf("%w: Initialize (card checkout)", ErrUnsupported)
}

// Verify is unsupported: Union Bank payments are verified through
// VerifyDynamicTransfer using the stored linking reference.
func (c *Client) Verify(context.Context, string, int64) (ports.Verification, error) {
	return ports.Verification{}, fmt.Errorf("%w: Verify (card requery)", ErrUnsupported)
}

// ValidateWebhook is unsupported: Union Bank webhooks are AES-CBC encrypted
// notifications decrypted by the webhook handler, not signed JSON events.
func (c *Client) ValidateWebhook([]byte, string) (ports.GatewayWebhook, error) {
	return ports.GatewayWebhook{}, fmt.Errorf("%w: ValidateWebhook", ErrUnsupported)
}

// Transfer generates a payment-scoped dynamic virtual account. Union Bank
// returns S14 when a transaction reference is reused; retry once with a fresh
// reference as required by the API.
func (c *Client) Transfer(ctx context.Context, input ports.InitializePayment) (ports.TransferInstruction, error) {
	reference := strings.TrimSpace(input.Reference)
	if reference == "" || input.AmountKobo <= 0 {
		return ports.TransferInstruction{}, errors.New("unionbank: transfer requires a reference and positive amount")
	}
	accountName := "Xego transaction"
	if slug, ok := input.Metadata["merchant_slug"]; ok && strings.TrimSpace(slug) != "" {
		accountName = "Xego " + strings.TrimSpace(slug)
	}
	currency := strings.TrimSpace(input.Currency)
	if currency == "" {
		currency = "NGN"
	}
	description := ""
	if input.Metadata != nil {
		description = strings.TrimSpace(input.Metadata["description"])
	}
	expiryHours := c.expiryHours
	if raw := strings.TrimSpace(input.Metadata["dva_expiry_hours"]); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			expiryHours = parsed
		}
	}
	request := DynamicAccountRequest{
		Reference:   reference,
		AccountName: accountName,
		AmountKobo:  input.AmountKobo,
		Currency:    currency,
		Description: description,
		Country:     "NG",
		ExpiryHours: expiryHours,
	}
	account, err := c.GenerateDynamicAccount(ctx, request)
	if IsCode(err, "S14") {
		request.Reference = freshReference(reference)
		account, err = c.GenerateDynamicAccount(ctx, request)
	}
	if err != nil {
		return ports.TransferInstruction{}, err
	}
	expiresAt := account.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = c.now().Add(time.Duration(expiryHours) * time.Hour)
	}
	validityMins := int(expiresAt.Sub(c.now()).Minutes())
	if validityMins <= 0 {
		validityMins = int(time.Duration(expiryHours) * time.Hour / time.Minute)
	}
	return ports.TransferInstruction{
		AccountNumber: account.AccountNumber,
		AccountName:   account.AccountName,
		BankName:      account.BankName,
		Reference:     account.LinkingReference,
		ExpiresAt:     expiresAt,
		ValidityMins:  validityMins,
	}, nil
}

// VerifyDynamicTransfer resolves the payment's stored linking reference and
// requeries Union Bank status. Only per-item code 00 with matching account,
// currency, and amount is success; S12 is failed; everything else is pending.
func (c *Client) VerifyDynamicTransfer(ctx context.Context, reference string, amountKobo int64) (ports.Verification, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" || amountKobo <= 0 {
		return ports.Verification{}, errors.New("unionbank: dynamic-transfer status requires reference and positive amount")
	}
	if c.instructions == nil {
		return ports.Verification{}, errors.New("unionbank: instruction lookup is not configured")
	}
	instruction, err := c.instructions.VirtualAccountInstructionByPaymentReference(ctx, reference)
	if err != nil {
		return ports.Verification{}, fmt.Errorf("unionbank: load virtual account instruction: %w", err)
	}
	query := TransactionQuery{}
	if linking := strings.TrimSpace(instruction.Reference); linking != "" {
		query.LinkingReference = linking
	} else if external := strings.TrimSpace(instruction.ExternalReference); external != "" {
		query.ExternalReference = external
	} else {
		return ports.Verification{}, errors.New("unionbank: virtual account instruction has no linking reference")
	}
	page, err := c.QueryTransactions(ctx, query)
	if errors.Is(err, ErrNotFound) {
		return pendingVerification(reference, "S404", "No Data Found", instruction), nil
	}
	if err != nil {
		return ports.Verification{}, fmt.Errorf("unionbank: dynamic-transfer status: %w", err)
	}
	if len(page.Transactions) == 0 {
		return pendingVerification(reference, page.Code, page.Message, instruction), nil
	}
	item := selectTransaction(page.Transactions, instruction.AccountNumber)
	if item.LinkingReference != "" && instruction.Reference != "" && item.LinkingReference != instruction.Reference {
		return ports.Verification{}, errors.New("unionbank: status transaction linking reference does not match instruction")
	}
	status := MapStatus(item.Code)
	amountResult := int64(0)
	if parsed, parseErr := ParseAmountKobo(item.Amount); parseErr == nil {
		amountResult = parsed
	}
	if status == "success" || status == "failed" {
		if err := ValidateTransaction(item, instruction.AccountNumber, "NGN", amountKobo); err != nil {
			return ports.Verification{}, err
		}
		amountResult = amountKobo
	}
	verification := ports.Verification{
		Reference:  reference,
		Status:     status,
		AmountKobo: amountResult,
		Currency:   "NGN",
		Domain:     "unionbank",
		Channel:    "bank_transfer",
		Metadata: map[string]string{
			"response_code":      item.Code,
			"message":            item.Message,
			"linking_reference":  item.LinkingReference,
			"external_reference": item.ExternalReference,
			"account_number":     item.AccountNumber,
			"account_bank":       item.BankName,
		},
		Message: item.Message,
	}
	if status == "success" {
		if paidAt := parseTransactionDate(item.Date); paidAt != nil {
			verification.PaidAt = paidAt
		}
	}
	return verification, nil
}

func selectTransaction(items []TransactionItem, accountNumber string) TransactionItem {
	accountNumber = strings.TrimSpace(accountNumber)
	if accountNumber != "" {
		for _, item := range items {
			if strings.TrimSpace(item.AccountNumber) == accountNumber {
				return item
			}
		}
	}
	return items[0]
}

func pendingVerification(reference, code, message string, instruction ports.TransferInstruction) ports.Verification {
	if strings.TrimSpace(code) == "" {
		code = "PENDING"
	}
	return ports.Verification{
		Reference:  reference,
		Status:     "pending",
		AmountKobo: 0,
		Currency:   "NGN",
		Domain:     "unionbank",
		Channel:    "bank_transfer",
		Metadata: map[string]string{
			"response_code":      code,
			"message":            message,
			"linking_reference":  instruction.Reference,
			"external_reference": instruction.ExternalReference,
			"account_number":     instruction.AccountNumber,
		},
		Message: message,
	}
}

func parseTransactionDate(value string) *time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.0",
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05",
		time.RFC3339,
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return &parsed
		}
	}
	return nil
}

func freshReference(reference string) string {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err == nil {
		return reference + "-" + hex.EncodeToString(suffix[:])
	}
	return reference + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}
