package unionbank

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const transactionPath = "/v1/merchant/account/transaction"

// ErrNotFound is returned when Union Bank responds S404 (No Data Found). It is
// a pending/not-yet-visible condition, not a failed payment.
var ErrNotFound = errors.New("unionbank: transaction not found")

// TransactionQuery selects exactly one status identifier. Page and PerPage
// apply to account-number queries and default to 1 and 25.
type TransactionQuery struct {
	LinkingReference  string
	ExternalReference string
	AccountNumber     string
	Page              int
	PerPage           int
}

// TransactionMetadata is the pagination metadata returned with status queries.
type TransactionMetadata struct {
	Page       int
	PerPage    int
	PageCount  int
	TotalCount int
}

// TransactionItem is one transaction returned in a status response. The item
// Code is authoritative; the top-level response code only wraps the response.
type TransactionItem struct {
	Reference           string
	LinkingReference    string
	ExternalReference   string
	Date                string
	Amount              string
	Currency            string
	Description         string
	AccountNumber       string
	BankName            string
	AccountName         string
	SenderBankCode      string
	SenderBankName      string
	SenderAccountNumber string
	SenderName          string
	Code                string
	Message             string
}

// TransactionPage is the decoded status query response.
type TransactionPage struct {
	Transactions []TransactionItem
	Metadata     TransactionMetadata
	Code         string
	Message      string
}

type transactionPageResponse struct {
	Transactions []transactionItemResponse `json:"transactions"`
	Metadata     struct {
		Page       int `json:"page"`
		PerPage    int `json:"perpage"`
		PageCount  int `json:"pagecount"`
		TotalCount int `json:"totalcount"`
	} `json:"_metadata"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type transactionItemResponse struct {
	Transaction struct {
		Reference         string `json:"reference"`
		LinkingReference  string `json:"linkingreference"`
		ExternalReference string `json:"externalreference"`
		Date              string `json:"date"`
	} `json:"transaction"`
	Order struct {
		Amount      string `json:"amount"`
		Description string `json:"description"`
		Currency    string `json:"currency"`
	} `json:"order"`
	Customer struct {
		Account struct {
			Number              string `json:"number"`
			Bank                string `json:"bank"`
			Name                string `json:"name"`
			SenderBankCode      string `json:"senderbankcode"`
			SenderBankName      string `json:"senderbankname"`
			SenderAccountNumber string `json:"senderaccountnumber"`
			SenderName          string `json:"sendername"`
		} `json:"account"`
	} `json:"customer"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// QueryTransactions queries transaction status by linking reference, external
// reference (webhook session ID), or account number. A top-level S404 returns
// an empty page together with ErrNotFound.
func (c *Client) QueryTransactions(ctx context.Context, query TransactionQuery) (TransactionPage, error) {
	linking := strings.TrimSpace(query.LinkingReference)
	external := strings.TrimSpace(query.ExternalReference)
	account := strings.TrimSpace(query.AccountNumber)
	identifiers := 0
	for _, value := range []string{linking, external, account} {
		if value != "" {
			identifiers++
		}
	}
	if identifiers != 1 {
		return TransactionPage{}, errors.New("unionbank: status query requires exactly one identifier")
	}
	values := url.Values{}
	switch {
	case linking != "":
		values.Set("linkingreference", linking)
	case external != "":
		values.Set("externalreference", external)
	case account != "":
		page := query.Page
		if page == 0 {
			page = 1
		}
		if page < 0 {
			return TransactionPage{}, errors.New("unionbank: status query page must be positive")
		}
		perPage := query.PerPage
		if perPage == 0 {
			perPage = 25
		}
		if perPage < 0 {
			return TransactionPage{}, errors.New("unionbank: status query perpage must be positive")
		}
		values.Set("accountnumber", account)
		values.Set("page", strconv.Itoa(page))
		values.Set("perpage", strconv.Itoa(perPage))
	}
	var response transactionPageResponse
	if err := c.doAuthorized(ctx, http.MethodGet, transactionPath+"?"+values.Encode(), nil, &response); err != nil {
		return TransactionPage{}, err
	}
	result := TransactionPage{
		Code:    strings.TrimSpace(response.Code),
		Message: strings.TrimSpace(response.Message),
		Metadata: TransactionMetadata{
			Page:       response.Metadata.Page,
			PerPage:    response.Metadata.PerPage,
			PageCount:  response.Metadata.PageCount,
			TotalCount: response.Metadata.TotalCount,
		},
	}
	for _, raw := range response.Transactions {
		result.Transactions = append(result.Transactions, TransactionItem{
			Reference:           strings.TrimSpace(raw.Transaction.Reference),
			LinkingReference:    strings.TrimSpace(raw.Transaction.LinkingReference),
			ExternalReference:   strings.TrimSpace(raw.Transaction.ExternalReference),
			Date:                strings.TrimSpace(raw.Transaction.Date),
			Amount:              strings.TrimSpace(raw.Order.Amount),
			Currency:            strings.TrimSpace(raw.Order.Currency),
			Description:         strings.TrimSpace(raw.Order.Description),
			AccountNumber:       strings.TrimSpace(raw.Customer.Account.Number),
			BankName:            strings.TrimSpace(raw.Customer.Account.Bank),
			AccountName:         strings.TrimSpace(raw.Customer.Account.Name),
			SenderBankCode:      strings.TrimSpace(raw.Customer.Account.SenderBankCode),
			SenderBankName:      strings.TrimSpace(raw.Customer.Account.SenderBankName),
			SenderAccountNumber: strings.TrimSpace(raw.Customer.Account.SenderAccountNumber),
			SenderName:          strings.TrimSpace(raw.Customer.Account.SenderName),
			Code:                strings.TrimSpace(raw.Code),
			Message:             strings.TrimSpace(raw.Message),
		})
	}
	if result.Code == "S404" || (result.Code != "" && strings.EqualFold(result.Code, "NO_DATA_FOUND")) {
		return result, ErrNotFound
	}
	return result, nil
}

// MapStatus maps a Union Bank per-item code to the normalized payment status:
// "00"/"0" is success, "S12" is failed, and everything else stays pending.
func MapStatus(code string) string {
	switch strings.TrimSpace(code) {
	case "00", "0":
		return "success"
	case "S12":
		return "failed"
	default:
		return "pending"
	}
}

// ValidateTransaction confirms a status item matches the expected destination
// account, currency, and amount before it can settle a payment.
func ValidateTransaction(item TransactionItem, expectedAccountNumber, expectedCurrency string, expectedAmountKobo int64) error {
	expectedAccountNumber = strings.TrimSpace(expectedAccountNumber)
	if expectedAccountNumber != "" && strings.TrimSpace(item.AccountNumber) != expectedAccountNumber {
		return fmt.Errorf("unionbank: transaction account %q does not match expected %q", item.AccountNumber, expectedAccountNumber)
	}
	currency := strings.TrimSpace(expectedCurrency)
	if currency == "" {
		currency = "NGN"
	}
	if !strings.EqualFold(strings.TrimSpace(item.Currency), currency) {
		return fmt.Errorf("unionbank: transaction currency %q does not match expected %q", item.Currency, currency)
	}
	amount, err := ParseAmountKobo(item.Amount)
	if err != nil {
		return fmt.Errorf("unionbank: transaction amount invalid: %w", err)
	}
	if amount != expectedAmountKobo {
		return fmt.Errorf("unionbank: transaction amount %d does not match expected %d", amount, expectedAmountKobo)
	}
	return nil
}
