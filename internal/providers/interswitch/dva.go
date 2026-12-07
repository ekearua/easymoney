package interswitch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"whatsapp-payment-demo/internal/ports"
)

// virtualAccountPath generates a Dynamic Virtual Account for bank-transfer
// collection on the payment gateway host.
const virtualAccountPath = "/paymentgateway/api/v1/virtualaccounts/transaction"

type virtualAccountRequest struct {
	MerchantCode         string `json:"merchantCode"`
	PayableCode          string `json:"payableCode"`
	CurrencyCode         string `json:"currencyCode"`
	Amount               string `json:"amount"`
	AccountName          string `json:"accountName"`
	TransactionReference string `json:"transactionReference"`
}

type virtualAccountResponse struct {
	AccountNumber        string `json:"accountNumber"`
	AccountName          string `json:"accountName"`
	BankName             string `json:"bankName"`
	Amount               int64  `json:"amount"`
	TransactionReference string `json:"transactionReference"`
	ResponseCode         string `json:"responseCode"`
	ValidityPeriodMins   int    `json:"validityPeriodMins"`
}

// Transfer generates a one-time dynamic virtual account for the payment so the
// customer can pay by bank transfer within the validity window.
func (c *Client) Transfer(ctx context.Context, input ports.InitializePayment) (ports.TransferInstruction, error) {
	if c.merchantCode == "" || c.payItemID == "" {
		return ports.TransferInstruction{}, errors.New("interswitch: merchant code and pay item id are required for virtual accounts")
	}
	accountName := "Xego transaction"
	if slug, ok := input.Metadata["merchant_slug"]; ok && strings.TrimSpace(slug) != "" {
		accountName = "Xego " + strings.TrimSpace(slug)
	}
	var resp virtualAccountResponse
	if err := c.doAuthorizedOn(ctx, c.virtualAccountBaseURL, http.MethodPost, virtualAccountPath, virtualAccountRequest{
		MerchantCode:         c.merchantCode,
		PayableCode:          c.payItemID,
		CurrencyCode:         NGN,
		Amount:               strconv.FormatInt(input.AmountKobo, 10),
		AccountName:          accountName,
		TransactionReference: input.Reference,
	}, &resp); err != nil {
		return ports.TransferInstruction{}, err
	}
	if resp.AccountNumber == "" {
		return ports.TransferInstruction{}, fmt.Errorf("interswitch virtual account returned no account number (responseCode %s)", resp.ResponseCode)
	}
	validity := resp.ValidityPeriodMins
	if validity <= 0 {
		validity = 30
	}
	return ports.TransferInstruction{
		AccountNumber: resp.AccountNumber,
		AccountName:   strings.TrimSpace(resp.AccountName),
		BankName:      strings.TrimSpace(resp.BankName),
		Reference:     strings.TrimSpace(resp.TransactionReference),
		ExpiresAt:     time.Now().Add(time.Duration(validity) * time.Minute),
		ValidityMins:  validity,
	}, nil
}

type dynamicTransferStatusResponse struct {
	ResponseCode                string `json:"responseCode"`
	ResponseDescription         string `json:"responseDescription"`
	TransactionReference        string `json:"transactionReference"`
	ChannelTransactionReference string `json:"channelTransactionReference"`
	Amount                      int64  `json:"amount"`
	RemittanceAmount            int64  `json:"remittanceAmount"`
	CustomerName                string `json:"customerName"`
}

// VerifyDynamicTransfer confirms a payment-scoped virtual-account credit using
// its merchant and transaction references. Only response code 00 is confirmed
// success; Z0 and unknown responses remain pending.
func (c *Client) VerifyDynamicTransfer(ctx context.Context, reference string, amountKobo int64) (ports.Verification, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" || strings.TrimSpace(c.merchantCode) == "" || amountKobo <= 0 {
		return ports.Verification{}, errors.New("interswitch virtual-account status requires merchant, reference, and positive amount")
	}
	query := url.Values{}
	query.Set("merchantCode", strings.TrimSpace(c.merchantCode))
	query.Set("transactionReference", reference)
	path := virtualAccountPath + "?" + query.Encode()
	var response dynamicTransferStatusResponse
	if err := c.doAuthorizedOn(ctx, c.virtualAccountBaseURL, http.MethodGet, path, nil, &response); err != nil {
		return ports.Verification{}, fmt.Errorf("interswitch dynamic-transfer status: %w", err)
	}
	if response.TransactionReference != "" && response.TransactionReference != reference {
		return ports.Verification{}, errors.New("interswitch dynamic-transfer status returned a mismatched reference")
	}
	status := "pending"
	if strings.TrimSpace(response.ResponseCode) == "00" {
		if response.TransactionReference != reference {
			return ports.Verification{}, errors.New("interswitch dynamic-transfer success omitted transaction reference")
		}
		status = "success"
	}
	message := strings.TrimSpace(response.ResponseDescription)
	return ports.Verification{
		Reference:  reference,
		Status:     status,
		AmountKobo: response.Amount,
		Currency:   "NGN",
		Domain:     strings.ToLower(c.mode),
		Channel:    "bank_transfer",
		Metadata: map[string]string{
			"response_code":                 strings.TrimSpace(response.ResponseCode),
			"response_description":          message,
			"channel_transaction_reference": strings.TrimSpace(response.ChannelTransactionReference),
			"remittance_amount_kobo":        strconv.FormatInt(response.RemittanceAmount, 10),
		},
		Message: message,
	}, nil
}
