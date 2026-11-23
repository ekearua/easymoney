// Interswitch Payouts API (https://docs.interswitchgroup.com/docs/payouts).
//
// This is the prefunded-wallet payouts service, distinct from the Quickteller
// v5 Send Money (TransferFunds) rail implemented in payout.go. It supports
// recipient lookup, single-call or two-step payout creation, and transaction
// status polling.
package interswitch

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"whatsapp-payment-demo/internal/ports"
)

const (
	payoutChannelBankTransfer = "BANK_TRANSFER"
	payoutCurrencyNGN         = "NGN"
)

// PayoutsRecipient is the destination account in the Payouts API.
type PayoutsRecipient struct {
	RecipientAccount string `json:"recipientAccount"`
	RecipientBank    string `json:"recipientBank"`
	CurrencyCode     string `json:"currencyCode"`
}

// PayoutsWalletDetails identifies the prefunded source wallet.
type PayoutsWalletDetails struct {
	PIN      string `json:"pin"`
	WalletID string `json:"walletId"`
}

// PayoutsLookupRequest verifies a recipient before a two-step payout.
type PayoutsLookupRequest struct {
	PayoutChannel        string           `json:"payoutChannel"`
	TransactionReference string           `json:"transactionReference"`
	Recipient            PayoutsRecipient `json:"recipient"`
}

// PayoutsLookupResponse is the normalized recipient lookup result.
type PayoutsLookupResponse struct {
	ID               int64  `json:"id"`
	Reference        string `json:"reference"`
	RecipientName    string `json:"recipientName"`
	RecipientAccount string `json:"recipientAccount"`
	RecipientBank    string `json:"recipientBank"`
	CurrencyCode     string `json:"currencyCode"`
	ResponseCode     string `json:"responseCode"`
	ResponseMessage  string `json:"responseMessage"`
}

// PayoutsCreateRequest creates a payout. When SingleCall is true, lookup and
// payout are performed in one request.
type PayoutsCreateRequest struct {
	TransactionReference string               `json:"transactionReference"`
	PayoutChannel        string               `json:"payoutChannel"`
	CurrencyCode         string               `json:"currencyCode"`
	Amount               float64              `json:"amount"`
	Narration            string               `json:"narration,omitempty"`
	SourceAccountName    string               `json:"sourceAccountName,omitempty"`
	SourceAccountNumber  string               `json:"sourceAccountNumber,omitempty"`
	WalletDetails        PayoutsWalletDetails `json:"walletDetails"`
	Recipient            PayoutsRecipient     `json:"recipient"`
	SingleCall           bool                 `json:"singleCall,omitempty"`
}

// PayoutsTransaction is the provider response for create/get payout calls.
type PayoutsTransaction struct {
	ID                   int64   `json:"id"`
	Reference            string  `json:"reference"`
	TransactionReference string  `json:"transactionReference"`
	ClientID             string  `json:"clientId"`
	RecipientAccount     string  `json:"recipientAccount"`
	RecipientBank        string  `json:"recipientBank"`
	RecipientName        string  `json:"recipientName"`
	SourceAccount        string  `json:"sourceAccount"`
	SourceAccountName    string  `json:"sourceAccountName"`
	SourceAccountNumber  string  `json:"sourceAccountNumber"`
	Provider             string  `json:"provider"`
	Channel              string  `json:"channel"`
	Amount               float64 `json:"amount"`
	Fee                  float64 `json:"fee"`
	Commission           float64 `json:"commission"`
	ResponseCode         string  `json:"responseCode"`
	ResponseDescription  string  `json:"responseDescription"`
	ResponseMessage      string  `json:"responseMessage"`
	CurrencyCode         string  `json:"currencyCode"`
	RetryCount           int     `json:"retryCount"`
	Status               string  `json:"status"`
	Narration            string  `json:"narration"`
	ProcessingReference  string  `json:"processingReference"`
	Reversed             bool    `json:"reversed"`
	WalletDebit          bool    `json:"walletDebit"`
	CreatedOn            string  `json:"createdOn"`
	LastUpdatedOn        string  `json:"lastUpdatedOn"`
}

// PayoutsReceivingInstitution is one receiving institution entry.
type PayoutsReceivingInstitution struct {
	Code    string `json:"code"`
	Name    string `json:"name"`
	NIPCode string `json:"nipCode"`
	CBNCode string `json:"cbnCode"`
}

func (c *Client) payoutsConfigured() bool {
	return strings.TrimSpace(c.payoutsBaseURL) != ""
}

func (c *Client) payoutsWalletConfigured() bool {
	return strings.TrimSpace(c.payoutsWalletID) != "" && strings.TrimSpace(c.payoutsWalletPIN) != ""
}

// LookupPayoutRecipient verifies a bank account through the Payouts API.
func (c *Client) LookupPayoutRecipient(ctx context.Context, req PayoutsLookupRequest) (PayoutsLookupResponse, error) {
	if !c.payoutsConfigured() {
		return PayoutsLookupResponse{}, errors.New("interswitch payouts: base URL is not configured")
	}
	if strings.TrimSpace(req.PayoutChannel) == "" {
		req.PayoutChannel = payoutChannelBankTransfer
	}
	if req.Recipient.CurrencyCode == "" {
		req.Recipient.CurrencyCode = payoutCurrencyNGN
	}
	var resp PayoutsLookupResponse
	if err := c.doAuthorizedOn(ctx, c.payoutsBaseURL, "POST", "/customer-lookup", req, &resp); err != nil {
		return PayoutsLookupResponse{}, err
	}
	return resp, nil
}

// CreatePayout submits a payout through the Payouts API.
func (c *Client) CreatePayout(ctx context.Context, req PayoutsCreateRequest) (PayoutsTransaction, error) {
	if !c.payoutsConfigured() {
		return PayoutsTransaction{}, errors.New("interswitch payouts: base URL is not configured")
	}
	if strings.TrimSpace(req.TransactionReference) == "" {
		return PayoutsTransaction{}, errors.New("interswitch payouts: transactionReference is required")
	}
	if strings.TrimSpace(req.PayoutChannel) == "" {
		req.PayoutChannel = payoutChannelBankTransfer
	}
	if strings.TrimSpace(req.CurrencyCode) == "" {
		req.CurrencyCode = payoutCurrencyNGN
	}
	if req.Recipient.CurrencyCode == "" {
		req.Recipient.CurrencyCode = req.CurrencyCode
	}
	if strings.TrimSpace(req.WalletDetails.WalletID) == "" {
		req.WalletDetails.WalletID = c.payoutsWalletID
	}
	if strings.TrimSpace(req.WalletDetails.PIN) == "" {
		req.WalletDetails.PIN = c.payoutsWalletPIN
	}
	if strings.TrimSpace(req.WalletDetails.WalletID) == "" || strings.TrimSpace(req.WalletDetails.PIN) == "" {
		return PayoutsTransaction{}, errors.New("interswitch payouts: walletDetails.walletId and walletDetails.pin are required")
	}
	var resp PayoutsTransaction
	if err := c.doAuthorizedOn(ctx, c.payoutsBaseURL, "POST", "", req, &resp); err != nil {
		return PayoutsTransaction{}, err
	}
	return resp, nil
}

// GetPayoutTransaction fetches a payout by transaction reference.
func (c *Client) GetPayoutTransaction(ctx context.Context, transactionReference string) (PayoutsTransaction, error) {
	if !c.payoutsConfigured() {
		return PayoutsTransaction{}, errors.New("interswitch payouts: base URL is not configured")
	}
	transactionReference = strings.TrimSpace(transactionReference)
	if transactionReference == "" {
		return PayoutsTransaction{}, errors.New("interswitch payouts: transactionReference is required")
	}
	var resp PayoutsTransaction
	path := "/" + url.PathEscape(transactionReference)
	if err := c.doAuthorizedOn(ctx, c.payoutsBaseURL, "GET", path, nil, &resp); err != nil {
		return PayoutsTransaction{}, err
	}
	return resp, nil
}

// ListPayoutReceivingInstitutions returns receiving institutions for payout channels.
func (c *Client) ListPayoutReceivingInstitutions(ctx context.Context, name, code string) ([]PayoutsReceivingInstitution, error) {
	if !c.payoutsConfigured() {
		return nil, errors.New("interswitch payouts: base URL is not configured")
	}
	q := url.Values{}
	if strings.TrimSpace(name) != "" {
		q.Set("name", strings.TrimSpace(name))
	}
	if strings.TrimSpace(code) != "" {
		q.Set("code", strings.TrimSpace(code))
	}
	path := "/receiving-institutions"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp []PayoutsReceivingInstitution
	if err := c.doAuthorizedOn(ctx, c.payoutsBaseURL, "GET", path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func payoutAmountNaira(amountKobo int64) float64 {
	return float64(amountKobo) / 100.0
}

func payoutsStatus(tx PayoutsTransaction) string {
	switch strings.ToUpper(strings.TrimSpace(tx.Status)) {
	case "SUCCESSFUL":
		return "succeeded"
	case "FAILED":
		return "failed"
	case "PROCESSING":
		return "pending"
	default:
		code := strings.TrimSpace(tx.ResponseCode)
		switch code {
		case "00":
			return "succeeded"
		case "09":
			return "pending"
		case "":
			return "pending"
		default:
			return "failed"
		}
	}
}

func payoutsMessage(tx PayoutsTransaction) string {
	msg := strings.TrimSpace(tx.ResponseDescription)
	if msg == "" {
		msg = strings.TrimSpace(tx.ResponseMessage)
	}
	if msg == "" {
		msg = strings.TrimSpace(tx.Status)
	}
	return msg
}

func payoutsExternalRef(tx PayoutsTransaction) string {
	for _, v := range []string{tx.ProcessingReference, tx.Reference, tx.TransactionReference} {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// PayoutViaPayoutsAPI executes a payout using the Interswitch Payouts API.
// It maps the provider-neutral PayoutRequest to the Payouts create request.
// AmountKobo is converted to NGN major units as required by the API.
func (c *Client) PayoutViaPayoutsAPI(ctx context.Context, request ports.PayoutRequest) (ports.PayoutResult, error) {
	if !c.payoutsConfigured() {
		return ports.PayoutResult{}, errors.New("interswitch payouts: base URL is not configured")
	}
	ref := strings.TrimSpace(request.Reference)
	if ref == "" {
		return ports.PayoutResult{}, errors.New("interswitch payouts: a unique transfer reference is required for the payout")
	}
	if strings.TrimSpace(request.AccountNumber) == "" || strings.TrimSpace(request.BankCode) == "" {
		return ports.PayoutResult{}, errors.New("interswitch payouts: destination account and bank code are required")
	}
	tx, err := c.CreatePayout(ctx, PayoutsCreateRequest{
		TransactionReference: ref,
		PayoutChannel:        payoutChannelBankTransfer,
		CurrencyCode:         payoutCurrencyNGN,
		Amount:               payoutAmountNaira(request.AmountKobo),
		Narration:            strings.TrimSpace(request.AccountName),
		SourceAccountName:    c.senderLastname,
		WalletDetails:        PayoutsWalletDetails{WalletID: c.payoutsWalletID, PIN: c.payoutsWalletPIN},
		Recipient: PayoutsRecipient{
			RecipientAccount: strings.TrimSpace(request.AccountNumber),
			RecipientBank:    strings.TrimSpace(request.BankCode),
			CurrencyCode:     payoutCurrencyNGN,
		},
		SingleCall: true,
	})
	if err != nil {
		return ports.PayoutResult{}, err
	}
	status := payoutsStatus(tx)
	result := ports.PayoutResult{
		ExternalRef: payoutsExternalRef(tx),
		Status:      status,
		Message:     payoutsMessage(tx),
	}
	if status == "pending" {
		return result, ports.ErrPayoutPending
	}
	return result, nil
}

// ReconcilePayoutViaPayoutsAPI polls the Payouts API for a transaction status.
func (c *Client) ReconcilePayoutViaPayoutsAPI(ctx context.Context, reference string) (ports.PayoutReconciliation, error) {
	tx, err := c.GetPayoutTransaction(ctx, reference)
	if err != nil {
		return ports.PayoutReconciliation{}, err
	}
	status := payoutsStatus(tx)
	reconcileStatus := ports.PayoutReconcilePending
	switch status {
	case "succeeded":
		reconcileStatus = ports.PayoutReconcileSucceeded
	case "failed":
		reconcileStatus = ports.PayoutReconcileFailed
	}
	return ports.PayoutReconciliation{
		Status:      reconcileStatus,
		ExternalRef: payoutsExternalRef(tx),
		Message:     payoutsMessage(tx),
		AmountKobo:  int64(tx.Amount*100 + 0.5),
		Currency:    strings.TrimSpace(tx.CurrencyCode),
	}, nil
}
