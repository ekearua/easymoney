package unionbank

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"whatsapp-payment-demo/internal/ports"
)

type fakeInstructionLookup struct {
	instruction ports.TransferInstruction
	err         error
	references  []string
}

func (f *fakeInstructionLookup) VirtualAccountInstructionByPaymentReference(_ context.Context, reference string) (ports.TransferInstruction, error) {
	f.references = append(f.references, reference)
	if f.err != nil {
		return ports.TransferInstruction{}, f.err
	}
	return f.instruction, nil
}

func newAdapterServer(t *testing.T, handlers map[string]func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ubn-pwbt-mw/v1/merchant/authenticate" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "token", "expires_in": 1800, "code": "00",
			})
			return
		}
		handler, ok := handlers[r.URL.Path]
		if !ok {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTransferDynamicAccountAndMetadata(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var captured recordedGenerateRequest
	srv := newAdapterServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/ubn-pwbt-mw/v1/merchant/account/generate": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&captured)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"transaction": map[string]any{"reference": "PAY-1", "linkingreference": "LINK-1"},
				"order":       map[string]any{"amount": "50.00", "currency": "NGN"},
				"customer": map[string]any{"account": map[string]any{
					"number": "2229775116", "bank": "UBN", "name": "XEGO LAGOS-LUNCHBOX", "type": "DYNAMIC",
					"expiry": map[string]any{"date": "2026-12-23 12:00:00 +0000"},
				}},
				"code": "S20", "message": "Successful",
			})
		},
	})
	options := testClientOptions(srv.URL)
	options.ExpiryHours = 1
	client := New(options)
	instruction, err := client.Transfer(context.Background(), ports.InitializePayment{
		Reference: "PAY-1", AmountKobo: 5_000, Currency: "ngn",
		Metadata: map[string]string{"merchant_slug": "lagos-lunchbox", "description": "Lunch", "dva_expiry_hours": "2"},
	})
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if captured.Customer.Account.Type != "DYNAMIC" || captured.Customer.Account.Expiry.Hours != 2 {
		t.Fatalf("account request = %+v", captured.Customer.Account)
	}
	if captured.Order.Amount != "50.00" || captured.Order.Currency != "NGN" || captured.Order.Description != "Lunch" || captured.Order.Country != "NG" {
		t.Fatalf("order request = %+v", captured.Order)
	}
	if captured.Customer.Account.Name != "Xego lagos-lunchbox" {
		t.Fatalf("account name = %q", captured.Customer.Account.Name)
	}
	if instruction.AccountNumber != "2229775116" || instruction.AccountName != "XEGO LAGOS-LUNCHBOX" || instruction.BankName != "Union Bank" {
		t.Fatalf("instruction = %+v", instruction)
	}
	if instruction.Reference != "LINK-1" {
		t.Fatalf("stored reference must be linking reference, got %q", instruction.Reference)
	}
	wantExpiry := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if !instruction.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("expiresAt = %v, want %v", instruction.ExpiresAt, wantExpiry)
	}
	if instruction.ValidityMins != 120 {
		t.Fatalf("validity mins = %d, want 120", instruction.ValidityMins)
	}
	if instruction.ExternalReference != "" {
		t.Fatalf("external reference should be empty before webhook, got %q", instruction.ExternalReference)
	}
}

func TestTransferRetriesS14WithFreshReference(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var references []string
	var authCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ubn-pwbt-mw/v1/merchant/authenticate":
			authCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token", "expires_in": 1800, "code": "00"})
		case "/ubn-pwbt-mw/v1/merchant/account/generate":
			var request recordedGenerateRequest
			_ = json.NewDecoder(r.Body).Decode(&request)
			mu.Lock()
			references = append(references, request.Transaction.Reference)
			index := len(references) - 1
			mu.Unlock()
			if index == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "S14", "message": "Transaction reference must be unique"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"transaction": map[string]any{"reference": request.Transaction.Reference, "linkingreference": "LINK-FRESH"},
				"customer": map[string]any{"account": map[string]any{
					"number": "2229775117", "bank": "UBN", "name": request.Customer.Account.Name, "type": "DYNAMIC",
				}},
				"code": "S20", "message": "Successful",
			})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	client := New(testClientOptions(srv.URL))
	instruction, err := client.Transfer(context.Background(), ports.InitializePayment{
		Reference: "PAY-DUPLICATE", AmountKobo: 10_000,
	})
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if len(references) != 2 {
		t.Fatalf("generate attempts = %d, want 2", len(references))
	}
	if references[0] != "PAY-DUPLICATE" || !strings.HasPrefix(references[1], "PAY-DUPLICATE-") || references[1] == references[0] {
		t.Fatalf("references = %v", references)
	}
	if instruction.Reference != "LINK-FRESH" || instruction.AccountNumber != "2229775117" {
		t.Fatalf("instruction = %+v", instruction)
	}
}

func TestTransferRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	client := New(testClientOptions("http://127.0.0.1:1"))
	if _, err := client.Transfer(context.Background(), ports.InitializePayment{Reference: "", AmountKobo: 100}); err == nil {
		t.Fatal("expected missing reference error")
	}
	if _, err := client.Transfer(context.Background(), ports.InitializePayment{Reference: "R", AmountKobo: 0}); err == nil {
		t.Fatal("expected invalid amount error")
	}
}

func TestVerifyDynamicTransferUsesStoredLinkingReferenceAndValidates(t *testing.T) {
	t.Parallel()
	var captured url.Values
	var mu sync.Mutex
	srv := newAdapterServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"/ubn-pwbt-mw/v1/merchant/account/transaction": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			captured = r.URL.Query()
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"transactions": []any{map[string]any{
					"transaction": map[string]any{
						"reference": "LINK-1", "linkingreference": "LINK-1", "externalreference": "SESSION-1",
						"date": "2026-12-23 10:00:00 +0000",
					},
					"order":    map[string]any{"amount": "1234.56", "currency": "NGN"},
					"customer": map[string]any{"account": map[string]any{"number": "2229775116", "bank": "UBN", "name": "XEGO"}},
					"code":     "00",
					"message":  "Successful",
				}},
				"_metadata": map[string]any{"page": 1, "perpage": 25, "pagecount": 1, "totalcount": 1},
				"code":      "SUCCESS",
			})
		},
	})
	lookup := &fakeInstructionLookup{instruction: ports.TransferInstruction{
		AccountNumber: "2229775116", AccountName: "XEGO", BankName: "Union Bank",
		Reference: "LINK-1", ExternalReference: "SESSION-1",
	}}
	options := testClientOptions(srv.URL)
	options.Instructions = lookup
	client := New(options)
	verification, err := client.VerifyDynamicTransfer(context.Background(), "PAY-REF-1", 123_456)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(lookup.references) != 1 || lookup.references[0] != "PAY-REF-1" {
		t.Fatalf("lookup references = %v", lookup.references)
	}
	if captured.Get("linkingreference") != "LINK-1" {
		t.Fatalf("status query must use linking reference, got %v", captured)
	}
	if verification.Reference != "PAY-REF-1" || verification.Status != "success" || verification.AmountKobo != 123_456 || verification.Currency != "NGN" || verification.Channel != "bank_transfer" || verification.Domain != "unionbank" {
		t.Fatalf("verification = %+v", verification)
	}
	if verification.PaidAt == nil || !verification.PaidAt.Equal(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("paidAt = %v", verification.PaidAt)
	}
	if verification.Metadata["linking_reference"] != "LINK-1" || verification.Metadata["external_reference"] != "SESSION-1" || verification.Metadata["response_code"] != "00" {
		t.Fatalf("metadata = %+v", verification.Metadata)
	}
}

func TestVerifyDynamicTransferFallsBackToExternalReferenceAndPendingStates(t *testing.T) {
	t.Parallel()
	t.Run("external reference fallback", func(t *testing.T) {
		t.Parallel()
		var captured url.Values
		srv := newAdapterServer(t, map[string]func(http.ResponseWriter, *http.Request){
			"/ubn-pwbt-mw/v1/merchant/account/transaction": func(w http.ResponseWriter, r *http.Request) {
				captured = r.URL.Query()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"transactions": []any{map[string]any{
						"transaction": map[string]any{"externalreference": "SESSION-1"},
						"order":       map[string]any{"amount": "0.00", "currency": "NGN"},
						"customer":    map[string]any{"account": map[string]any{"number": "2229775116"}},
						"code":        "S10", "message": "Pending",
					}},
					"code": "SUCCESS",
				})
			},
		})
		lookup := &fakeInstructionLookup{instruction: ports.TransferInstruction{
			AccountNumber: "2229775116", ExternalReference: "SESSION-1",
		}}
		options := testClientOptions(srv.URL)
		options.Instructions = lookup
		client := New(options)
		verification, err := client.VerifyDynamicTransfer(context.Background(), "PAY-REF", 5_000)
		if err != nil {
			t.Fatalf("verify: %v", err)
		}
		if captured.Get("externalreference") != "SESSION-1" {
			t.Fatalf("query = %v", captured)
		}
		if verification.Status != "pending" || verification.Reference != "PAY-REF" || verification.AmountKobo != 0 {
			t.Fatalf("verification = %+v", verification)
		}
	})

	t.Run("s404 stays pending", func(t *testing.T) {
		t.Parallel()
		srv := newAdapterServer(t, map[string]func(http.ResponseWriter, *http.Request){
			"/ubn-pwbt-mw/v1/merchant/account/transaction": func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"transactions": []any{}, "code": "S404", "message": "No Data Found",
				})
			},
		})
		lookup := &fakeInstructionLookup{instruction: ports.TransferInstruction{AccountNumber: "2229775116", Reference: "LINK-1"}}
		options := testClientOptions(srv.URL)
		options.Instructions = lookup
		client := New(options)
		verification, err := client.VerifyDynamicTransfer(context.Background(), "PAY-REF", 5_000)
		if err != nil {
			t.Fatalf("verify: %v", err)
		}
		if verification.Status != "pending" || verification.Metadata["response_code"] != "S404" {
			t.Fatalf("verification = %+v", verification)
		}
	})

	t.Run("empty transaction list stays pending", func(t *testing.T) {
		t.Parallel()
		srv := newAdapterServer(t, map[string]func(http.ResponseWriter, *http.Request){
			"/ubn-pwbt-mw/v1/merchant/account/transaction": func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"transactions": []any{}, "code": "SUCCESS", "message": "Successful"})
			},
		})
		lookup := &fakeInstructionLookup{instruction: ports.TransferInstruction{AccountNumber: "2229775116", Reference: "LINK-1"}}
		options := testClientOptions(srv.URL)
		options.Instructions = lookup
		client := New(options)
		verification, err := client.VerifyDynamicTransfer(context.Background(), "PAY-REF", 5_000)
		if err != nil {
			t.Fatalf("verify: %v", err)
		}
		if verification.Status != "pending" {
			t.Fatalf("verification = %+v", verification)
		}
	})
}

func TestVerifyDynamicTransferRejectsMismatchesAndInvalidInstructions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		instruction ports.TransferInstruction
		lookupErr   error
		itemCode    string
		itemAmount  string
		itemAcct    string
		itemLinking string
		wantErr     bool
		wantStatus  string
	}{
		{name: "missing lookup", lookupErr: errors.New("db down"), wantErr: true},
		{name: "no references", instruction: ports.TransferInstruction{AccountNumber: "222"}, wantErr: true},
		{name: "amount mismatch on success", instruction: ports.TransferInstruction{AccountNumber: "222", Reference: "LINK-1"}, itemCode: "00", itemAmount: "99.99", itemAcct: "222", itemLinking: "LINK-1", wantErr: true},
		{name: "account mismatch on success", instruction: ports.TransferInstruction{AccountNumber: "222", Reference: "LINK-1"}, itemCode: "00", itemAmount: "50.00", itemAcct: "111", itemLinking: "LINK-1", wantErr: true},
		{name: "linking mismatch", instruction: ports.TransferInstruction{AccountNumber: "222", Reference: "LINK-1"}, itemCode: "00", itemAmount: "50.00", itemAcct: "222", itemLinking: "LINK-OTHER", wantErr: true},
		{name: "failed S12 with matching amount", instruction: ports.TransferInstruction{AccountNumber: "222", Reference: "LINK-1"}, itemCode: "S12", itemAmount: "50.00", itemAcct: "222", itemLinking: "LINK-1", wantStatus: "failed"},
		{name: "unknown code stays pending despite bad amount", instruction: ports.TransferInstruction{AccountNumber: "222", Reference: "LINK-1"}, itemCode: "S99", itemAmount: "0.00", itemAcct: "222", itemLinking: "LINK-1", wantStatus: "pending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newAdapterServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"/ubn-pwbt-mw/v1/merchant/account/transaction": func(w http.ResponseWriter, _ *http.Request) {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"transactions": []any{map[string]any{
							"transaction": map[string]any{"reference": "LINK-1", "linkingreference": tc.itemLinking},
							"order":       map[string]any{"amount": tc.itemAmount, "currency": "NGN"},
							"customer":    map[string]any{"account": map[string]any{"number": tc.itemAcct}},
							"code":        tc.itemCode, "message": "result",
						}},
						"code": "SUCCESS",
					})
				},
			})
			lookup := &fakeInstructionLookup{instruction: tc.instruction, err: tc.lookupErr}
			options := testClientOptions(srv.URL)
			options.Instructions = lookup
			client := New(options)
			verification, err := client.VerifyDynamicTransfer(context.Background(), "PAY-REF", 5_000)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got verification %+v", verification)
				}
				return
			}
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if verification.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q (%+v)", verification.Status, tc.wantStatus, verification)
			}
		})
	}
}

func TestVerifyDynamicTransferRequiresConfiguredLookup(t *testing.T) {
	t.Parallel()
	client := New(testClientOptions("http://127.0.0.1:1"))
	if _, err := client.VerifyDynamicTransfer(context.Background(), "PAY", 100); err == nil {
		t.Fatal("expected missing lookup error")
	}
	if _, err := client.VerifyDynamicTransfer(context.Background(), "", 100); err == nil {
		t.Fatal("expected missing reference error")
	}
	if _, err := client.VerifyDynamicTransfer(context.Background(), "PAY", 0); err == nil {
		t.Fatal("expected invalid amount error")
	}
}

func TestUnsupportedGatewayMethods(t *testing.T) {
	t.Parallel()
	client := New(testClientOptions("http://127.0.0.1:1"))
	ctx := context.Background()
	if _, err := client.Initialize(ctx, ports.InitializePayment{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Initialize error = %v", err)
	}
	if _, err := client.Verify(ctx, "PAY", 100); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Verify error = %v", err)
	}
	if _, err := client.ValidateWebhook([]byte(`{}`), ""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("ValidateWebhook error = %v", err)
	}
}
