package interswitch

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"whatsapp-payment-demo/internal/ports"
)

func TestFulfilDataSuccess(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != vtuRechargePath || r.Method != http.MethodPost {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("TerminalId"); got != "TD-TEST" {
			t.Fatalf("TerminalId header = %q, want token terminal TD-TEST", got)
		}
		var req vtuRechargeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.PaymentCode != "10903" {
			t.Fatalf("paymentCode = %q, want 10903", req.PaymentCode)
		}
		if req.CustomerID != "2348031234567" || req.CustomerMobile != "2348031234567" {
			t.Fatalf("unexpected customer fields: %+v", req)
		}
		if req.Amount != "100000" {
			t.Fatalf("amount = %q, want 100000", req.Amount)
		}
		if req.RequestReference != "145300000001" {
			t.Fatalf("invalid requestReference %q", req.RequestReference)
		}
		if req.CustomerEmail != "payer@example.com" {
			t.Fatalf("customerEmail = %q, want payer@example.com", req.CustomerEmail)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vtuRechargeResponse{
			TransactionRef:       "PBL|Web|3PBL0001|MTNVTU1|010223180453|4WNYQJ3NDB",
			ResponseCode:         "90000",
			ResponseDescription:  "Success",
			ResponseCodeGrouping: "SUCCESSFUL",
		})
	})

	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	result, err := client.FulfilData(context.Background(), ports.DataFulfilmentRequest{
		RequestCode:       "REQ-001",
		ProviderReference: "145300000001",
		NetworkCode:       "MTN",
		PlanCode:          "ISW_MTN_10903",
		ProviderSKU:       "10903",
		BeneficiaryPhone:  "+2348031234567",
		CustomerEmail:     "payer@example.com",
		AmountKobo:        100000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "fulfilled" {
		t.Fatalf("status = %q, want fulfilled", result.Status)
	}
	if result.ProviderReference != "145300000001" {
		t.Fatalf("unexpected provider reference %q", result.ProviderReference)
	}
}

func TestFulfilDataPendingOnProcessing(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vtuRechargeResponse{ResponseCode: "90000", ResponseDescription: "Billing On Progress", ResponseCodeGrouping: "SUCCESSFUL"})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	result, err := client.FulfilData(context.Background(), ports.DataFulfilmentRequest{RequestCode: "REQ-002", ProviderReference: "145300000002", PlanCode: "ISW_MTN_10903", ProviderSKU: "10903", BeneficiaryPhone: "08031234567", AmountKobo: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "pending" {
		t.Fatalf("status = %q, want pending", result.Status)
	}
}

func TestFulfilDataRejected(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vtuRechargeResponse{ResponseCode: "90001", ResponseDescription: "Invalid customer/phone number", ResponseCodeGrouping: "FAILED"})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	result, err := client.FulfilData(context.Background(), ports.DataFulfilmentRequest{RequestCode: "REQ-003", ProviderReference: "145300000003", PlanCode: "ISW_MTN_10903", ProviderSKU: "10903", BeneficiaryPhone: "08031234567", AmountKobo: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "failed" {
		t.Fatalf("status = %q, want failed (result=%+v)", result.Status, result)
	}
}

func TestNormalizeVTURechargeResultUsesResponseCodeGroupingOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		response vtuRechargeResponse
		want     string
	}{
		{name: "approved", response: vtuRechargeResponse{ResponseCode: "90000", ResponseCodeGrouping: "SUCCESSFUL"}, want: "fulfilled"},
		{name: "provider pending code despite successful grouping", response: vtuRechargeResponse{ResponseCode: "90009", ResponseCodeGrouping: "SUCCESSFUL"}, want: "pending"},
		{name: "pending grouping", response: vtuRechargeResponse{ResponseCode: "10001", ResponseCodeGrouping: "PENDING"}, want: "pending"},
		{name: "explicit failure", response: vtuRechargeResponse{ResponseCode: "90001", ResponseCodeGrouping: "FAILED"}, want: "failed"},
		{name: "unknown non-success response fails closed", response: vtuRechargeResponse{ResponseCode: "80000"}, want: "failed"},
		{name: "empty response treated as pending", response: vtuRechargeResponse{}, want: "pending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, _ := normalizeVTURechargeResult(tc.response)
			if status != tc.want {
				t.Fatalf("status = %q, want %q", status, tc.want)
			}
		})
	}
}

func TestFulfilDataSubmissionErrorCarriesReferenceForReconciliation(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "temporary provider error", http.StatusBadGateway)
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	result, err := client.FulfilData(context.Background(), ports.DataFulfilmentRequest{
		ProviderReference: "145300000004", PlanCode: "ISW_MTN_10903", ProviderSKU: "10903",
		BeneficiaryPhone: "08031234567", AmountKobo: 100000,
	})
	if err == nil {
		t.Fatal("expected provider transport/status error")
	}
	if result.Status != "pending" || result.ProviderReference != "145300000004" {
		t.Fatalf("submission error lost its reconciliation reference: %+v", result)
	}
}

func TestCheckDataStatusCompleted(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != vtuTransactionsPath {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("requestRef"); got != "145300000001" {
			t.Fatalf("requestRef = %q, want 145300000001", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vtuQueryResponse{
			RequestReference:        "145300000001",
			Status:                  "Completed",
			TransactionResponseCode: "90000",
			TransactionRef:          "PBL|Web|3PBL0001|MTNVTU1|010223180453|4WNYQJ3NDB",
			Amount:                  "100000",
		})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	result, err := client.CheckDataStatus(context.Background(), "145300000001")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "fulfilled" {
		t.Fatalf("status = %q, want fulfilled", result.Status)
	}
	if result.ProviderReference != "145300000001" {
		t.Fatalf("provider reference = %q, want 145300000001", result.ProviderReference)
	}
}

func TestCheckDataStatusMapsQuicktellerStatusesConservatively(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status string
		code   string
		group  string
		want   string
	}{
		{name: "complete status", status: "Complete", code: "90000", want: "fulfilled"},
		{name: "completed status", status: "Completed", code: "90000", want: "fulfilled"},
		{name: "successful grouping", code: "90000", group: "SUCCESSFUL", want: "fulfilled"},
		{name: "failed grouping", status: "", code: "90001", group: "FAILED", want: "failed"},
		{name: "pending response code", code: "90009", group: "SUCCESSFUL", want: "pending"},
		{name: "unknown response fails closed", status: "NewStatus", code: "80000", group: "", want: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{
					"Status": tc.status, "TransactionResponseCode": tc.code,
					"ResponseCodeGrouping": tc.group,
				})
			})
			client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
			result, err := client.CheckDataStatus(context.Background(), "145300000001")
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != tc.want {
				t.Fatalf("status = %q, want %q (result=%+v)", result.Status, tc.want, result)
			}
		})
	}
}

func TestValidateDataCustomerUsesCollectionContract(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != vtuCustomerCheckPath {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("TerminalId"); got != "TD-TEST" {
			t.Fatalf("TerminalId header = %q, want token terminal TD-TEST", got)
		}
		var req vtuCustomerValidationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.TerminalID != "TD-TEST" || len(req.Customers) != 1 ||
			req.Customers[0].PaymentCode != "10903" || req.Customers[0].CustomerID != "2348031234567" {
			t.Fatalf("unexpected customer validation request: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vtuCustomerValidationResponse{
			ResponseCode: "90000", ResponseGrouping: "SUCCESSFUL",
		})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	if err := client.ValidateDataCustomer(context.Background(), "10903", "+2348031234567"); err != nil {
		t.Fatalf("ValidateDataCustomer returned error: %v", err)
	}
}

func TestValidateDataCustomerFailsClosedOnUnconfirmedResponse(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vtuCustomerValidationResponse{
			ResponseCode: "40100", ResponseDescription: "Internal server error", ResponseGrouping: "SUCCESSFUL",
		})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	if err := client.ValidateDataCustomer(context.Background(), "10903", "08031234567"); err == nil {
		t.Fatal("expected unconfirmed validation to fail closed")
	}
}

func TestFulfilDataRequiresPersistedRequestReference(t *testing.T) {
	t.Parallel()
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: "http://localhost", TransferBaseURL: "http://localhost", TerminalID: "TERM1"})
	_, err := client.FulfilData(context.Background(), ports.DataFulfilmentRequest{
		RequestCode: "REQ-004", PlanCode: "ISW_MTN_10903", ProviderSKU: "10903", BeneficiaryPhone: "08031234567", AmountKobo: 100000,
	})
	if err == nil || !strings.Contains(err.Error(), "persisted request reference") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateDataPlanRejectsNonQuicktellerSKU(t *testing.T) {
	t.Parallel()
	client := New(Options{})
	if err := client.ValidateDataPlan("MTN1GB", "10903", 100000); err == nil {
		t.Fatal("expected non-provider SKU to be rejected before payment")
	}
	if err := client.ValidateDataPlan("ISW_MTN_4444009", "4444009", 100000); err != nil {
		t.Fatalf("valid Quickteller payment code rejected: %v", err)
	}
}

func TestCheckDataStatusFailedByResponseCodeGrouping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  string
		group string
		desc  string
	}{
		{"failed grouping", "90006", "FAILED", "Declined"},
		{"failure grouping", "90020", "FAILURE", "Reversed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(vtuQueryResponse{RequestReference: "REF1", TransactionResponseCode: tc.code, ResponseCodeGrouping: tc.group, ResponseDescription: tc.desc})
			})
			client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
			result, err := client.CheckDataStatus(context.Background(), "REF1")
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != "failed" {
				t.Fatalf("status = %q, want failed", result.Status)
			}
		})
	}
}

func TestFulfilDataMissingPaymentCode(t *testing.T) {
	t.Parallel()
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: "http://localhost", TransferBaseURL: "http://localhost", TerminalID: "TERM1"})
	_, err := client.FulfilData(context.Background(), ports.DataFulfilmentRequest{PlanCode: "ISW_MTN_1", BeneficiaryPhone: "08031234567", AmountKobo: 1000, RequestCode: "REQ"})
	if err == nil || !strings.Contains(err.Error(), "paymentCode") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGetVTUPaymentItems(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/services/options" || r.URL.Query().Get("serviceid") != "687" {
			t.Fatalf("unexpected %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"PaymentItems": []map[string]any{
				{"Id": "01", "Name": "Airtel 100MB Daily", "Amount": "10000", "IsAmountFixed": true, "PaymentCode": "10903"},
			},
			"ResponseCode": "90000", "ResponseCodeGrouping": "SUCCESSFUL",
		})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, TransferBaseURL: srv.URL, TerminalID: "TERM1"})
	items, err := client.GetVTUPaymentItems(context.Background(), 687)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].PaymentCode != "10903" || !items[0].IsAmountFixed {
		t.Fatalf("unexpected items: %+v", items)
	}
}
