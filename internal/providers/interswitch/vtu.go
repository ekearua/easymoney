package interswitch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"whatsapp-payment-demo/internal/ports"
)

// Quickteller Service v5 Airtime/Data Recharge (VTU) uses the Transactions
// endpoint on the Quickteller v5 host (see client transferBaseURL). The
// recharge request is keyed by requestReference and identified by paymentCode.
const (
	vtuTransactionsPath  = "/Transactions"
	vtuRechargePath      = "/Transactions/"
	vtuCustomerCheckPath = "/Transactions/validatecustomers"
)

type vtuRechargeRequest struct {
	PaymentCode      string `json:"paymentCode"`
	CustomerID       string `json:"customerId"`
	CustomerMobile   string `json:"customerMobile"`
	CustomerEmail    string `json:"customerEmail,omitempty"`
	Amount           string `json:"amount"`
	RequestReference string `json:"requestReference"`
}

// vtuRechargeResponse captures the fields returned by POST /Transactions for a
// recharge request. Field names vary slightly across environments, so we accept
// common casings.
type vtuRechargeResponse struct {
	TransactionRef       string `json:"TransactionRef"`
	TransactionReference string `json:"transactionRef"`
	ApprovedAmount       string `json:"ApprovedAmount"`
	ResponseCode         string `json:"ResponseCode"`
	ResponseDescription  string `json:"ResponseDescription"`
	ResponseCodeGrouping string `json:"ResponseCodeGrouping"`
}

// vtuQueryResponse captures the fields returned by GET /Transactions?requestRef=.
type vtuQueryResponse struct {
	Amount                  string `json:"amount"`
	Customer                string `json:"customer"`
	CustomerMobile          string `json:"customerMobile"`
	RequestReference        string `json:"requestReference"`
	RequestRef              string `json:"requestRef"`
	Status                  string `json:"status"`
	TransactionRef          string `json:"transactionRef"`
	TransactionReference    string `json:"TransactionReference"`
	TransactionResponseCode string `json:"transactionResponseCode"`
	ResponseCode            string `json:"ResponseCode"`
	ResponseDescription     string `json:"ResponseDescription"`
	ResponseCodeGrouping    string `json:"ResponseCodeGrouping"`
}

type vtuCustomerValidationRequest struct {
	Customers  []vtuCustomerValidationSubject `json:"customers"`
	TerminalID string                         `json:"TerminalId"`
}

type vtuCustomerValidationSubject struct {
	PaymentCode string `json:"PaymentCode"`
	CustomerID  string `json:"CustomerId"`
}

type vtuCustomerValidationResponse struct {
	ResponseCode        string `json:"ResponseCode"`
	ResponseDescription string `json:"ResponseDescription"`
	ResponseGrouping    string `json:"ResponseCodeGrouping"`
}

// FulfilData purchases a fixed-price airtime/data item through Quickteller v5.
// ProviderSKU is its paymentCode, and ProviderReference is the pre-persisted
// request reference used for idempotency and later status queries.
func (c *Client) FulfilData(ctx context.Context, request ports.DataFulfilmentRequest) (ports.DataFulfilmentResult, error) {
	paymentCode := strings.TrimSpace(request.ProviderSKU)
	if err := c.ValidateDataPlan(request.PlanCode, paymentCode, request.AmountKobo); err != nil {
		return ports.DataFulfilmentResult{}, err
	}
	phone := vtuCustomerPhone(request.BeneficiaryPhone)
	if !validVTUCustomerPhone(phone) {
		return ports.DataFulfilmentResult{}, errors.New("interswitch VTU: beneficiary phone must be a valid Nigerian mobile number")
	}
	requestReference := strings.TrimSpace(request.ProviderReference)
	if !validVTURequestReference(requestReference) {
		return ports.DataFulfilmentResult{}, errors.New("interswitch VTU: a persisted request reference is required")
	}
	amount := strconv.FormatInt(request.AmountKobo, 10)
	if request.AmountKobo <= 0 {
		return ports.DataFulfilmentResult{}, errors.New("interswitch VTU: amount must be greater than zero")
	}
	if _, err := c.token.AccessToken(ctx); err != nil {
		return ports.DataFulfilmentResult{ProviderReference: requestReference, Status: "pending"}, err
	}
	terminalID := strings.TrimSpace(c.terminalID())
	if terminalID == "" {
		return ports.DataFulfilmentResult{}, errors.New("interswitch VTU: terminal ID is required")
	}

	var resp vtuRechargeResponse
	if err := c.doAuthorizedOn(ctx, c.vtuBaseURL(), http.MethodPost, vtuRechargePath, vtuRechargeRequest{
		PaymentCode:      paymentCode,
		CustomerID:       phone,
		CustomerMobile:   phone,
		CustomerEmail:    strings.TrimSpace(request.CustomerEmail),
		Amount:           amount,
		RequestReference: requestReference,
	}, &resp); err != nil {
		return ports.DataFulfilmentResult{
			ProviderReference: requestReference,
			Status:            "pending",
			Message:           "waiting for provider status confirmation",
		}, fmt.Errorf("interswitch VTU submission outcome is unknown: %w", err)
	}

	providerRef := requestReference
	txnRef := firstNonEmptyVTU(strings.TrimSpace(resp.TransactionRef), strings.TrimSpace(resp.TransactionReference))
	status, message := normalizeVTURechargeResult(resp)
	return ports.DataFulfilmentResult{
		ProviderReference: providerRef,
		Status:            status,
		Message:           messageWithRef(message, txnRef),
	}, nil
}

// ValidateDataCustomer performs the collection's customer validation step
// before a Quickteller airtime/data recharge is submitted.
func (c *Client) ValidateDataCustomer(ctx context.Context, paymentCode, customerID string) error {
	paymentCode = strings.TrimSpace(paymentCode)
	customerID = vtuCustomerPhone(customerID)
	if !validVTUCustomerPhone(customerID) {
		return errors.New("interswitch VTU customer validation requires a valid customer phone")
	}
	if !validVTUPaymentCode(paymentCode) {
		return errors.New("interswitch VTU: paymentCode must contain only digits")
	}
	if _, err := c.token.AccessToken(ctx); err != nil {
		return errors.New("interswitch VTU customer validation was not confirmed")
	}
	terminalID := strings.TrimSpace(c.terminalID())
	if terminalID == "" {
		return errors.New("interswitch VTU customer validation requires a terminal ID")
	}
	var response vtuCustomerValidationResponse
	err := c.doAuthorizedOn(ctx, c.vtuBaseURL(), http.MethodPost, vtuCustomerCheckPath, vtuCustomerValidationRequest{
		Customers:  []vtuCustomerValidationSubject{{PaymentCode: paymentCode, CustomerID: customerID}},
		TerminalID: terminalID,
	}, &response)
	if err != nil {
		return errors.New("interswitch VTU customer validation was not confirmed")
	}
	if strings.TrimSpace(response.ResponseCode) != "90000" ||
		!strings.EqualFold(strings.TrimSpace(response.ResponseGrouping), "SUCCESSFUL") {
		return errors.New("interswitch VTU customer validation was not confirmed")
	}
	return nil
}

// ValidateDataPlan ensures the local catalog's provider SKU and price are
// compatible with Quickteller's fixed-payment-code recharge request.
func (c *Client) ValidateDataPlan(planCode, paymentCode string, amountKobo int64) error {
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(planCode)), "ISW_") {
		return errors.New("interswitch VTU: plan is not from the synchronized Interswitch catalog")
	}
	if !validVTUPaymentCode(paymentCode) {
		return errors.New("interswitch VTU: paymentCode must contain only digits; sync the Interswitch catalog")
	}
	if amountKobo <= 0 {
		return errors.New("interswitch VTU: plan amount must be positive")
	}
	return nil
}

// CheckDataStatus requeries a VTU transaction by its requestReference.
func (c *Client) CheckDataStatus(ctx context.Context, providerReference string) (ports.DataFulfilmentResult, error) {
	requestReference := strings.TrimSpace(providerReference)
	if requestReference == "" {
		return ports.DataFulfilmentResult{Status: "pending", Message: "missing Interswitch VTU request reference"}, nil
	}
	query := url.Values{}
	query.Set("requestRef", requestReference)
	var resp vtuQueryResponse
	if err := c.doAuthorizedOn(ctx, c.vtuBaseURL(), http.MethodGet, vtuTransactionsPath+"?"+query.Encode(), nil, &resp); err != nil {
		return ports.DataFulfilmentResult{}, err
	}
	txnRef := firstNonEmptyVTU(strings.TrimSpace(resp.TransactionRef), strings.TrimSpace(resp.TransactionReference))
	status, message := normalizeVTUQueryResult(resp)
	return ports.DataFulfilmentResult{
		ProviderReference: requestReference,
		Status:            status,
		Message:           messageWithRef(message, txnRef),
	}, nil
}

func (c *Client) vtuBaseURL() string {
	if base := strings.TrimRight(strings.TrimSpace(c.transferBaseURL), "/"); base != "" {
		return base
	}
	if strings.EqualFold(c.mode, "LIVE") {
		return liveTransferHost
	}
	return testTransferHost
}

// doAuthorizedVTUDiscovery performs a read-only VTU/Quickteller discovery GET.
// In TEST mode with no explicit transfer base URL override, it falls back to the
// alternate known sandbox host when the primary host fails (e.g. QA rejects a
// passport-sandbox token, or the sandbox host does not serve a v5 rail).
func (c *Client) doAuthorizedVTUDiscovery(ctx context.Context, path string, target any) error {
	base := c.vtuBaseURL()
	err := c.doAuthorizedOn(ctx, base, http.MethodGet, path, nil, target)
	if err == nil {
		return nil
	}
	if strings.TrimSpace(c.transferBaseURL) != "" || strings.EqualFold(c.mode, "LIVE") {
		return err
	}
	alt := sandboxTransferHost
	switch {
	case strings.EqualFold(base, sandboxTransferHost):
		alt = testTransferHost
	case strings.EqualFold(base, testTransferHost):
		alt = sandboxTransferHost
	default:
		return err
	}
	if alt == "" || strings.EqualFold(alt, base) {
		return err
	}
	if retryErr := c.doAuthorizedOn(ctx, alt, http.MethodGet, path, nil, target); retryErr == nil {
		return nil
	}
	return err
}

func normalizeVTURechargeResult(resp vtuRechargeResponse) (status, message string) {
	code := strings.TrimSpace(resp.ResponseCode)
	group := strings.ToUpper(strings.TrimSpace(resp.ResponseCodeGrouping))
	desc := strings.TrimSpace(resp.ResponseDescription)
	msg := firstNonEmptyVTU(desc, group, code)
	switch {
	case group == "FAILED" || group == "FAILURE":
		return "failed", firstNonEmptyVTU(msg, "provider rejected the request")
	case isVTUPendingCode(code) || group == "PENDING":
		return "pending", firstNonEmptyVTU(msg, "awaiting provider confirmation")
	case code == "90000" && (group == "SUCCESSFUL" || group == ""):
		if isPendingDescription(desc) {
			return "pending", firstNonEmptyVTU(msg, "awaiting provider confirmation")
		}
		return "fulfilled", firstNonEmptyVTU(msg, "successful")
	case code == "" && group == "" && desc == "":
		return "pending", "awaiting provider confirmation"
	default:
		return "failed", firstNonEmptyVTU(msg, "provider returned a non-success response")
	}
}

func normalizeVTUQueryResult(resp vtuQueryResponse) (status, message string) {
	code := strings.TrimSpace(firstNonEmptyVTU(resp.TransactionResponseCode, resp.ResponseCode))
	group := strings.ToUpper(strings.TrimSpace(resp.ResponseCodeGrouping))
	desc := strings.TrimSpace(resp.ResponseDescription)
	msg := firstNonEmptyVTU(desc, group, code)
	switch {
	case group == "FAILED" || group == "FAILURE":
		return "failed", firstNonEmptyVTU(msg, "provider returned a failed status")
	case isVTUPendingCode(code) || group == "PENDING":
		return "pending", firstNonEmptyVTU(msg, "awaiting provider confirmation")
	case code == "90000" && (group == "SUCCESSFUL" || group == ""):
		if isPendingDescription(desc) {
			return "pending", firstNonEmptyVTU(msg, "awaiting provider confirmation")
		}
		return "fulfilled", firstNonEmptyVTU(msg, "successful")
	case code == "" && group == "" && desc == "":
		return "pending", "awaiting provider confirmation"
	default:
		return "failed", firstNonEmptyVTU(msg, "provider returned a non-success response")
	}
}

func isVTUPendingCode(code string) bool {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "900A0", "90009", "10001", "09", "S0":
		return true
	default:
		return false
	}
}

func isPendingDescription(desc string) bool {
	d := strings.ToLower(strings.TrimSpace(desc))
	return strings.Contains(d, "pending") || strings.Contains(d, "processing") || strings.Contains(d, "progress")
}

func messageWithRef(message, txnRef string) string {
	message = strings.TrimSpace(message)
	txnRef = strings.TrimSpace(txnRef)
	if txnRef == "" {
		return message
	}
	if message == "" {
		return "TransactionRef: " + txnRef
	}
	if strings.Contains(message, txnRef) {
		return message
	}
	return message + " (TransactionRef: " + txnRef + ")"
}

func validVTURequestReference(reference string) bool {
	reference = strings.TrimSpace(reference)
	switch len(reference) {
	case 12:
		for _, r := range reference {
			if r < '0' || r > '9' {
				return false
			}
		}
		return true
	case 16:
		for _, r := range reference {
			if (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func validVTUPaymentCode(paymentCode string) bool {
	if paymentCode == "" {
		return false
	}
	for _, digit := range paymentCode {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func validVTUCustomerPhone(phone string) bool {
	if len(phone) != 13 || !strings.HasPrefix(phone, "234") {
		return false
	}
	for _, digit := range phone {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

// vtuCustomerPhone normalizes a beneficiary phone number to the international
// format shown in the v5 recharge examples (e.g. 234805673157).
func vtuCustomerPhone(phone string) string {
	phone = strings.TrimSpace(phone)
	phone = strings.TrimPrefix(phone, "+")
	// Keep digits only.
	var b strings.Builder
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	switch {
	case strings.HasPrefix(digits, "234") && len(digits) >= 13:
		return digits
	case strings.HasPrefix(digits, "0") && len(digits) == 11:
		return "234" + digits[1:]
	case len(digits) == 10:
		return "234" + digits
	default:
		return digits
	}
}

func firstNonEmptyVTU(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// --- Discovery helpers (Quickteller Service v5) ---

// VTUCategory represents a service category (e.g. Mobile/Recharge).
type VTUCategory struct {
	ID          int    `json:"Id"`
	Name        string `json:"Name"`
	Description string `json:"Description"`
}

// VTUBiller represents a telco/biller within a category.
type VTUBiller struct {
	ID             int    `json:"Id"`
	Name           string `json:"Name"`
	ShortName      string `json:"ShortName"`
	Narration      string `json:"Narration"`
	CustomerField1 string `json:"CustomerField1"`
	CurrencyCode   string `json:"CurrencyCode"`
	CurrencySymbol string `json:"CurrencySymbol"`
	AmountType     int    `json:"AmountType"`
	CategoryID     int    `json:"CategoryId"`
	CategoryName   string `json:"CategoryName"`
	NetworkID      string `json:"NetworkId"`
	ProductCode    string `json:"ProductCode"`
	Type           string `json:"Type"`
}

// VTUPaymentItem represents a payment option/bundle with the PaymentCode used
// for recharge requests.
type VTUPaymentItem struct {
	ID              string `json:"Id"`
	Name            string `json:"Name"`
	BillerName      string `json:"BillerName"`
	ConsumerIDField string `json:"ConsumerIdField"`
	Code            string `json:"Code"`
	BillerType      string `json:"BillerType"`
	ItemFee         string `json:"ItemFee"`
	Amount          string `json:"Amount"`
	BillerID        string `json:"BillerId"`
	BillerCategory  string `json:"BillerCategoryId"`
	CurrencyCode    string `json:"CurrencyCode"`
	CurrencySymbol  string `json:"CurrencySymbol"`
	IsAmountFixed   bool   `json:"IsAmountFixed"`
	PaymentCode     string `json:"PaymentCode"`
	AmountType      int    `json:"AmountType"`
	PaydirectItem   string `json:"PaydirectItemCode"`
}

type vtuCategoriesResponse struct {
	BillerCategories []VTUCategory `json:"BillerCategories"`
	ResponseCode     string        `json:"ResponseCode"`
	ResponseGrouping string        `json:"ResponseCodeGrouping"`
}

type vtuServicesResponse struct {
	BillerList struct {
		Count    int `json:"Count"`
		Category []struct {
			ID          int         `json:"Id"`
			Name        string      `json:"Name"`
			Description string      `json:"Description"`
			Billers     []VTUBiller `json:"Billers"`
		} `json:"Category"`
	} `json:"BillerList"`
	ResponseCode     string `json:"ResponseCode"`
	ResponseGrouping string `json:"ResponseCodeGrouping"`
}

type vtuOptionsResponse struct {
	PaymentItems     []VTUPaymentItem `json:"PaymentItems"`
	ResponseCode     string           `json:"ResponseCode"`
	ResponseGrouping string           `json:"ResponseCodeGrouping"`
}

// GetVTUCategories lists service categories (Step 1). Airtime/data recharge is
// typically under the "Mobile/Recharge" category (commonly id 4).
func (c *Client) GetVTUCategories(ctx context.Context) ([]VTUCategory, error) {
	var resp vtuCategoriesResponse
	if err := c.doAuthorizedVTUDiscovery(ctx, "/services/categories", &resp); err != nil {
		return nil, err
	}
	return resp.BillerCategories, nil
}

// GetVTUBillers lists billers/telcos within a category (Step 2), e.g. categoryId=4.
func (c *Client) GetVTUBillers(ctx context.Context, categoryID int) ([]VTUBiller, error) {
	path := "/services?categoryId=" + strconv.Itoa(categoryID)
	var resp vtuServicesResponse
	if err := c.doAuthorizedVTUDiscovery(ctx, path, &resp); err != nil {
		return nil, err
	}
	for _, cat := range resp.BillerList.Category {
		if cat.ID == categoryID || categoryID == 0 {
			return cat.Billers, nil
		}
	}
	// Fallback: return billers from the first matching/category block if any.
	if len(resp.BillerList.Category) == 1 {
		return resp.BillerList.Category[0].Billers, nil
	}
	return nil, nil
}

// GetVTUPaymentItems lists payment items/options for a biller service (Step 3),
// including the PaymentCode required for recharge requests.
func (c *Client) GetVTUPaymentItems(ctx context.Context, serviceID int) ([]VTUPaymentItem, error) {
	path := "/services/options?serviceid=" + strconv.Itoa(serviceID)
	var resp vtuOptionsResponse
	if err := c.doAuthorizedVTUDiscovery(ctx, path, &resp); err != nil {
		return nil, err
	}
	return resp.PaymentItems, nil
}
