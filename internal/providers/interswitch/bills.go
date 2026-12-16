package interswitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"whatsapp-payment-demo/internal/ports"
)

type billCustomerValidationResponse struct {
	ResponseCode        string `json:"ResponseCode"`
	ResponseDescription string `json:"ResponseDescription"`
	ResponseGrouping    string `json:"ResponseCodeGrouping"`
	Customers           []struct {
		PaymentCode     string `json:"PaymentCode"`
		CustomerID      string `json:"CustomerId"`
		FullName        string `json:"FullName"`
		CustomerName    string `json:"CustomerName"`
		FirstName       string `json:"FirstName"`
		LastName        string `json:"LastName"`
		ResponseCode    string `json:"ResponseCode"`
		ResponseMessage string `json:"ResponseDescription"`
	} `json:"Customers"`
}

func (c *Client) ListBillCategories(ctx context.Context) ([]ports.BillCategory, error) {
	cats, err := c.GetVTUCategories(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ports.BillCategory, 0, len(cats))
	for _, cat := range cats {
		out = append(out, ports.BillCategory{ID: cat.ID, Name: strings.TrimSpace(cat.Name), Description: strings.TrimSpace(cat.Description)})
	}
	return out, nil
}

func (c *Client) ListBillBillers(ctx context.Context, categoryID int) ([]ports.BillBiller, error) {
	billers, err := c.GetVTUBillers(ctx, categoryID)
	if err != nil {
		return nil, err
	}
	out := make([]ports.BillBiller, 0, len(billers))
	for _, b := range billers {
		out = append(out, ports.BillBiller{
			ID: b.ID, Name: strings.TrimSpace(b.Name), ShortName: strings.TrimSpace(b.ShortName),
			CustomerField1: strings.TrimSpace(b.CustomerField1), CurrencyCode: strings.TrimSpace(b.CurrencyCode),
			AmountType: b.AmountType, CategoryID: b.CategoryID, CategoryName: strings.TrimSpace(b.CategoryName),
		})
	}
	return out, nil
}

func (c *Client) ListBillItems(ctx context.Context, serviceID int) ([]ports.BillItem, error) {
	items, err := c.GetVTUPaymentItems(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	out := make([]ports.BillItem, 0, len(items))
	for _, item := range items {
		amountKobo, _ := parseVTUAmountKobo(item.Amount)
		surchargeKobo, _ := parseVTUAmountKobo(item.ItemFee)
		out = append(out, ports.BillItem{
			ID: strings.TrimSpace(item.ID), Name: strings.TrimSpace(item.Name), Code: strings.TrimSpace(item.Code),
			AmountKobo: amountKobo, IsAmountFixed: item.IsAmountFixed, PaymentCode: strings.TrimSpace(item.PaymentCode),
			AmountType: item.AmountType, CurrencyCode: strings.TrimSpace(item.CurrencyCode), SurchargeKobo: surchargeKobo,
		})
	}
	return out, nil
}

func (c *Client) ValidateBillCustomer(ctx context.Context, paymentCode, customerID string) (ports.BillCustomerValidation, error) {
	paymentCode = strings.TrimSpace(paymentCode)
	customerID = strings.TrimSpace(customerID)
	if !validVTUPaymentCode(paymentCode) {
		return ports.BillCustomerValidation{}, errors.New("interswitch VTU: paymentCode must contain only digits")
	}
	if customerID == "" {
		return ports.BillCustomerValidation{}, errors.New("customer ID is required")
	}
	if _, err := c.token.AccessToken(ctx); err != nil {
		return ports.BillCustomerValidation{}, errors.New("interswitch VTU customer validation was not confirmed")
	}
	terminalID := strings.TrimSpace(c.terminalID())
	if terminalID == "" {
		return ports.BillCustomerValidation{}, errors.New("interswitch VTU customer validation requires a terminal ID")
	}
	var response billCustomerValidationResponse
	err := c.doAuthorizedOn(ctx, c.vtuBaseURL(), http.MethodPost, vtuCustomerCheckPath, vtuCustomerValidationRequest{
		Customers:  []vtuCustomerValidationSubject{{PaymentCode: paymentCode, CustomerID: customerID}},
		TerminalID: terminalID,
	}, &response)
	if err != nil {
		return ports.BillCustomerValidation{}, errors.New("interswitch VTU customer validation was not confirmed")
	}
	if strings.TrimSpace(response.ResponseCode) != "90000" || !strings.EqualFold(strings.TrimSpace(response.ResponseGrouping), "SUCCESSFUL") {
		return ports.BillCustomerValidation{}, errors.New("interswitch VTU customer validation was not confirmed")
	}
	name := ""
	if len(response.Customers) > 0 {
		cust := response.Customers[0]
		name = firstNonEmptyVTU(strings.TrimSpace(cust.FullName), strings.TrimSpace(cust.CustomerName), strings.TrimSpace(strings.TrimSpace(cust.FirstName+" "+cust.LastName)))
		if c := strings.TrimSpace(cust.ResponseCode); c != "" && c != "90000" {
			return ports.BillCustomerValidation{}, errors.New("interswitch VTU customer validation was not confirmed")
		}
	}
	return ports.BillCustomerValidation{CustomerID: customerID, CustomerName: name, Raw: map[string]string{"customerName": name}}, nil
}

func (c *Client) PayBill(ctx context.Context, request ports.BillFulfilmentRequest) (ports.BillFulfilmentResult, error) {
	paymentCode := strings.TrimSpace(request.PaymentCode)
	if !validVTUPaymentCode(paymentCode) {
		return ports.BillFulfilmentResult{}, errors.New("interswitch VTU: paymentCode must contain only digits")
	}
	customerID := strings.TrimSpace(request.CustomerID)
	if customerID == "" {
		return ports.BillFulfilmentResult{}, errors.New("interswitch VTU: customer ID is required")
	}
	requestReference := strings.TrimSpace(request.RequestReference)
	if requestReference == "" {
		requestReference = strings.TrimSpace(request.ProviderReference)
	}
	if !validVTURequestReference(requestReference) {
		return ports.BillFulfilmentResult{}, errors.New("interswitch VTU: a persisted request reference is required")
	}
	if request.AmountKobo <= 0 {
		return ports.BillFulfilmentResult{}, errors.New("interswitch VTU: amount must be greater than zero")
	}
	if _, err := c.token.AccessToken(ctx); err != nil {
		return ports.BillFulfilmentResult{ProviderReference: requestReference, Status: "pending"}, err
	}
	terminalID := strings.TrimSpace(c.terminalID())
	if terminalID == "" {
		return ports.BillFulfilmentResult{}, errors.New("interswitch VTU: terminal ID is required")
	}
	customerMobile := vtuCustomerPhone(request.CustomerMobile)
	if customerMobile == "" {
		customerMobile = customerID
	}
	var raw map[string]any
	if err := c.doAuthorizedOn(ctx, c.vtuBaseURL(), http.MethodPost, vtuRechargePath, vtuRechargeRequest{
		PaymentCode:      paymentCode,
		CustomerID:       customerID,
		CustomerMobile:   customerMobile,
		CustomerEmail:    strings.TrimSpace(request.CustomerEmail),
		Amount:           strconv.FormatInt(request.AmountKobo, 10),
		RequestReference: requestReference,
	}, &raw); err != nil {
		return ports.BillFulfilmentResult{ProviderReference: requestReference, Status: "pending", Message: "waiting for provider status confirmation"}, fmt.Errorf("interswitch VTU submission outcome is unknown: %w", err)
	}
	return normalizeBillResult(requestReference, raw), nil
}

func (c *Client) CheckBillStatus(ctx context.Context, providerReference string) (ports.BillFulfilmentResult, error) {
	requestReference := strings.TrimSpace(providerReference)
	if requestReference == "" {
		return ports.BillFulfilmentResult{Status: "pending", Message: "missing Interswitch VTU request reference"}, nil
	}
	query := url.Values{}
	query.Set("requestRef", requestReference)
	var raw map[string]any
	if err := c.doAuthorizedOn(ctx, c.vtuBaseURL(), http.MethodGet, vtuTransactionsPath+"?"+query.Encode(), nil, &raw); err != nil {
		return ports.BillFulfilmentResult{}, err
	}
	return normalizeBillResult(requestReference, raw), nil
}

func normalizeBillResult(requestReference string, raw map[string]any) ports.BillFulfilmentResult {
	code := firstMapString(raw, "ResponseCode", "responseCode", "TransactionResponseCode", "transactionResponseCode")
	group := strings.ToUpper(firstMapString(raw, "ResponseCodeGrouping", "responseCodeGrouping"))
	desc := firstMapString(raw, "ResponseDescription", "responseDescription")
	txnRef := firstMapString(raw, "TransactionRef", "transactionRef", "TransactionReference", "transactionReference")
	token := extractBillToken(raw)
	status, message := normalizeVTUResponseCode(code, group, desc)
	return ports.BillFulfilmentResult{
		ProviderReference: requestReference,
		Status:            status,
		Message:           messageWithRef(firstNonEmptyVTU(message, desc, group, code), txnRef),
		Token:             token,
		Raw:               flattenStringMap(raw),
	}
}

func normalizeVTUResponseCode(code, group, desc string) (status, message string) {
	code = strings.TrimSpace(code)
	group = strings.ToUpper(strings.TrimSpace(group))
	desc = strings.TrimSpace(desc)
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

func extractBillToken(raw map[string]any) string {
	// Common power/token keys seen across Quickteller/Interswitch responses.
	keys := []string{"Token", "token", "RechargePIN", "rechargePIN", "RechargePin", "PinCode", "pinCode", "PIN", "pin"}
	for _, k := range keys {
		if v := strings.TrimSpace(fmt.Sprint(raw[k])); v != "" && v != "<nil>" && !strings.EqualFold(v, "null") {
			return v
		}
	}
	// Nested common containers.
	for _, containerKey := range []string{"AdditionalInfo", "additionalInfo", "TransactionDetails", "transactionDetails", "PhcnTokenDetails", "phcnTokenDetails"} {
		if nested, ok := raw[containerKey]; ok {
			switch v := nested.(type) {
			case map[string]any:
				if token := extractBillToken(v); token != "" {
					return token
				}
			case string:
				// Sometimes JSON string containing token details.
				var m map[string]any
				if json.Unmarshal([]byte(v), &m) == nil {
					if token := extractBillToken(m); token != "" {
						return token
					}
				}
			}
		}
	}
	return ""
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" && !strings.EqualFold(s, "null") {
				return s
			}
		}
	}
	return ""
}

func flattenStringMap(raw map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range raw {
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "" || s == "<nil>" || strings.EqualFold(s, "null") {
			continue
		}
		// Avoid nesting blobs; keep simple scalar values.
		switch v.(type) {
		case map[string]any, []any:
			continue
		default:
			out[k] = s
		}
	}
	return out
}

func parseVTUAmountKobo(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	// Amounts are usually minor units (kobo) as strings; accept integer.
	if strings.Contains(raw, ".") {
		parts := strings.SplitN(raw, ".", 2)
		whole := parts[0]
		frac := parts[1]
		if len(frac) > 2 {
			frac = frac[:2]
		}
		for len(frac) < 2 {
			frac += "0"
		}
		n, err := strconv.ParseInt(whole+frac, 10, 64)
		return n, err
	}
	return strconv.ParseInt(raw, 10, 64)
}
