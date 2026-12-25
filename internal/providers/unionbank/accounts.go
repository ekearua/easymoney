package unionbank

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"whatsapp-payment-demo/internal/ports"
)

const (
	generateAccountPath = "/v1/merchant/account/generate"
	expiryDateLayout    = "2006-01-02 15:04:05 -0700"
)

// StaticAccountRequest creates a reusable standing virtual account.
type StaticAccountRequest struct {
	Reference   string
	AccountName string
	Description string
	Country     string
}

// DynamicAccountRequest creates a payment-scoped virtual account valid for a
// number of hours.
type DynamicAccountRequest struct {
	Reference   string
	AccountName string
	AmountKobo  int64
	Currency    string
	Description string
	Country     string
	ExpiryHours int
}

// VirtualAccount is a generated static or dynamic Union Bank account.
type VirtualAccount struct {
	AccountNumber    string
	AccountName      string
	BankName         string
	BankCode         string
	Reference        string
	LinkingReference string
	ExpiresAt        time.Time
	ExpiryHours      int
	ResponseCode     string
}

type generateAccountRequest struct {
	Transaction generateTransaction `json:"transaction"`
	Order       *generateOrder      `json:"order,omitempty"`
	Customer    generateCustomer    `json:"customer"`
}

type generateTransaction struct {
	Reference string `json:"reference"`
}

type generateOrder struct {
	Amount      string `json:"amount,omitempty"`
	Currency    string `json:"currency,omitempty"`
	Description string `json:"description,omitempty"`
	Country     string `json:"country,omitempty"`
}

type generateCustomer struct {
	Account generateAccount `json:"account"`
}

type generateAccount struct {
	Name   string          `json:"name"`
	Type   string          `json:"type"`
	Expiry *generateExpiry `json:"expiry,omitempty"`
}

type generateExpiry struct {
	Hours int `json:"hours"`
}

type generateAccountResponse struct {
	Transaction struct {
		Reference        string `json:"reference"`
		LinkingReference string `json:"linkingreference"`
	} `json:"transaction"`
	Order struct {
		Amount   string `json:"amount"`
		Currency string `json:"currency"`
	} `json:"order"`
	Customer struct {
		Account struct {
			Number string `json:"number"`
			Bank   string `json:"bank"`
			Name   string `json:"name"`
			Type   string `json:"type"`
			Expiry struct {
				Date string `json:"date"`
			} `json:"expiry"`
		} `json:"account"`
	} `json:"customer"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// GenerateStaticAccount creates a reusable static virtual account.
func (c *Client) GenerateStaticAccount(ctx context.Context, request StaticAccountRequest) (VirtualAccount, error) {
	reference := strings.TrimSpace(request.Reference)
	accountName := strings.TrimSpace(request.AccountName)
	if reference == "" {
		return VirtualAccount{}, errors.New("unionbank: static account requires a transaction reference")
	}
	if accountName == "" {
		return VirtualAccount{}, errors.New("unionbank: static account requires an account name")
	}
	body := generateAccountRequest{
		Transaction: generateTransaction{Reference: reference},
		Customer: generateCustomer{Account: generateAccount{
			Name: accountName,
			Type: "STATIC",
		}},
	}
	if description := strings.TrimSpace(request.Description); description != "" || strings.TrimSpace(request.Country) != "" {
		body.Order = &generateOrder{
			Description: description,
			Country:     strings.TrimSpace(request.Country),
		}
	}
	return c.generateAccount(ctx, body, 0, reference, accountName)
}

// GenerateDynamicAccount creates a payment-scoped dynamic virtual account.
func (c *Client) GenerateDynamicAccount(ctx context.Context, request DynamicAccountRequest) (VirtualAccount, error) {
	reference := strings.TrimSpace(request.Reference)
	accountName := strings.TrimSpace(request.AccountName)
	if reference == "" {
		return VirtualAccount{}, errors.New("unionbank: dynamic account requires a transaction reference")
	}
	if accountName == "" {
		return VirtualAccount{}, errors.New("unionbank: dynamic account requires an account name")
	}
	if request.AmountKobo <= 0 {
		return VirtualAccount{}, errors.New("unionbank: dynamic account requires a positive amount")
	}
	if request.ExpiryHours <= 0 {
		return VirtualAccount{}, errors.New("unionbank: dynamic account requires a positive expiry in hours")
	}
	amount, err := FormatAmountKobo(request.AmountKobo)
	if err != nil {
		return VirtualAccount{}, err
	}
	currency := strings.ToUpper(strings.TrimSpace(request.Currency))
	if currency == "" {
		currency = "NGN"
	}
	country := strings.TrimSpace(request.Country)
	if country == "" {
		country = "NG"
	}
	body := generateAccountRequest{
		Transaction: generateTransaction{Reference: reference},
		Order: &generateOrder{
			Amount:      amount,
			Currency:    currency,
			Description: strings.TrimSpace(request.Description),
			Country:     country,
		},
		Customer: generateCustomer{Account: generateAccount{
			Name:   accountName,
			Type:   "DYNAMIC",
			Expiry: &generateExpiry{Hours: request.ExpiryHours},
		}},
	}
	return c.generateAccount(ctx, body, request.ExpiryHours, reference, accountName)
}

func (c *Client) generateAccount(ctx context.Context, body generateAccountRequest, expiryHours int, fallbackReference, fallbackName string) (VirtualAccount, error) {
	var response generateAccountResponse
	if err := c.doAuthorized(ctx, http.MethodPost, generateAccountPath, body, &response); err != nil {
		return VirtualAccount{}, err
	}
	if strings.TrimSpace(response.Code) != "S20" {
		code := strings.TrimSpace(response.Code)
		if code == "" {
			code = "INVALID_RESPONSE"
		}
		return VirtualAccount{}, &APIError{Code: code, Message: strings.TrimSpace(response.Message)}
	}
	accountNumber := strings.TrimSpace(response.Customer.Account.Number)
	if accountNumber == "" {
		return VirtualAccount{}, errors.New("unionbank: account generation returned no account number")
	}
	linkingReference := strings.TrimSpace(response.Transaction.LinkingReference)
	if linkingReference == "" {
		return VirtualAccount{}, errors.New("unionbank: account generation returned no linking reference")
	}
	reference := strings.TrimSpace(response.Transaction.Reference)
	if reference == "" {
		reference = fallbackReference
	}
	accountName := strings.TrimSpace(response.Customer.Account.Name)
	if accountName == "" {
		accountName = fallbackName
	}
	account := VirtualAccount{
		AccountNumber:    accountNumber,
		AccountName:      accountName,
		BankName:         displayBankName(response.Customer.Account.Bank),
		BankCode:         strings.TrimSpace(response.Customer.Account.Bank),
		Reference:        reference,
		LinkingReference: linkingReference,
		ExpiryHours:      expiryHours,
		ResponseCode:     strings.TrimSpace(response.Code),
	}
	if expiryHours > 0 {
		date := strings.TrimSpace(response.Customer.Account.Expiry.Date)
		if parsed, err := time.Parse(expiryDateLayout, date); err == nil {
			account.ExpiresAt = parsed
		} else {
			account.ExpiresAt = c.now().Add(time.Duration(expiryHours) * time.Hour)
		}
	}
	return account, nil
}

func displayBankName(bank string) string {
	bank = strings.TrimSpace(bank)
	if bank == "" || strings.EqualFold(bank, "UBN") {
		return "Union Bank"
	}
	return bank
}

// StandingVirtualAccount is a reusable static account reserved for a wallet
// holder so bank transfers can always be received.
type StandingVirtualAccount struct {
	AccountNumber        string
	AccountName          string
	BankName             string
	TransactionReference string
	LinkingReference     string
	ResponseCode         string
}

// ReserveStandingAccount provisions a reusable static virtual account.
func (c *Client) ReserveStandingAccount(ctx context.Context, reference, accountName string) (StandingVirtualAccount, error) {
	reference = strings.TrimSpace(reference)
	accountName = strings.TrimSpace(accountName)
	account, err := c.GenerateStaticAccount(ctx, StaticAccountRequest{
		Reference:   reference,
		AccountName: accountName,
		Country:     "NG",
	})
	if IsCode(err, "S14") {
		account, err = c.GenerateStaticAccount(ctx, StaticAccountRequest{
			Reference:   freshReference(reference),
			AccountName: accountName,
			Country:     "NG",
		})
	}
	if err != nil {
		return StandingVirtualAccount{}, err
	}
	return StandingVirtualAccount{
		AccountNumber:        account.AccountNumber,
		AccountName:          account.AccountName,
		BankName:             account.BankName,
		TransactionReference: account.Reference,
		LinkingReference:     account.LinkingReference,
		ResponseCode:         account.ResponseCode,
	}, nil
}

var _ = ports.TransferInstruction{}
