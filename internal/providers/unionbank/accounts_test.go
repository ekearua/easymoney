package unionbank

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedGenerateRequest struct {
	Transaction struct {
		Reference string `json:"reference"`
	} `json:"transaction"`
	Order struct {
		Amount      string `json:"amount"`
		Currency    string `json:"currency"`
		Description string `json:"description"`
		Country     string `json:"country"`
	} `json:"order"`
	Customer struct {
		Account struct {
			Name   string `json:"name"`
			Type   string `json:"type"`
			Expiry struct {
				Hours int `json:"hours"`
			} `json:"expiry"`
		} `json:"account"`
	} `json:"customer"`
}

func newGenerateServer(t *testing.T, respond func(index int, request recordedGenerateRequest) any) (*httptest.Server, *[]recordedGenerateRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []recordedGenerateRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ubn-pwbt-mw/v1/merchant/authenticate":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "token", "expires_in": 1800, "code": "00",
			})
		case "/ubn-pwbt-mw/v1/merchant/account/generate":
			if r.Method != http.MethodPost {
				t.Fatalf("generate method = %s", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer token" {
				t.Fatalf("Authorization = %q", got)
			}
			var request recordedGenerateRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatalf("decode generate body: %v", err)
			}
			mu.Lock()
			requests = append(requests, request)
			index := len(requests) - 1
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(respond(index, request))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func TestGenerateStaticAccountRequestAndResponse(t *testing.T) {
	t.Parallel()
	srv, requests := newGenerateServer(t, func(_ int, request recordedGenerateRequest) any {
		if request.Customer.Account.Type != "STATIC" {
			t.Fatalf("account type = %q", request.Customer.Account.Type)
		}
		if request.Customer.Account.Expiry.Hours != 0 {
			t.Fatalf("static account must not send expiry hours: %+v", request.Customer.Account.Expiry)
		}
		if request.Order.Amount != "" || request.Order.Currency != "" {
			t.Fatalf("static account must not send order amount/currency")
		}
		if request.Order.Description != "Wallet funding" || request.Order.Country != "NG" {
			t.Fatalf("unexpected static order: %+v", request.Order)
		}
		if request.Transaction.Reference != "STATIC-REF-1" || request.Customer.Account.Name != "Ada Okafor" {
			t.Fatalf("unexpected static request: %+v", request)
		}
		return map[string]any{
			"transaction": map[string]any{"reference": "STATIC-REF-1", "linkingreference": "LINK-STATIC-1"},
			"customer": map[string]any{"account": map[string]any{
				"number": "2229775116", "bank": "UBN", "name": "ADA OKAFOR", "type": "STATIC",
			}},
			"code": "S20", "message": "Successful",
		}
	})
	client := New(testClientOptions(srv.URL))
	account, err := client.GenerateStaticAccount(context.Background(), StaticAccountRequest{
		Reference: "STATIC-REF-1", AccountName: "Ada Okafor", Description: "Wallet funding", Country: "NG",
	})
	if err != nil {
		t.Fatalf("generate static: %v", err)
	}
	if len(*requests) != 1 {
		t.Fatalf("requests = %d", len(*requests))
	}
	if account.AccountNumber != "2229775116" || account.AccountName != "ADA OKAFOR" {
		t.Fatalf("unexpected account: %+v", account)
	}
	if account.BankName != "Union Bank" || account.BankCode != "UBN" {
		t.Fatalf("bank mapping = %q/%q", account.BankName, account.BankCode)
	}
	if account.Reference != "STATIC-REF-1" || account.LinkingReference != "LINK-STATIC-1" {
		t.Fatalf("references = %q/%q", account.Reference, account.LinkingReference)
	}
	if !account.ExpiresAt.IsZero() {
		t.Fatalf("static account should not have expiry, got %v", account.ExpiresAt)
	}
}

func TestGenerateDynamicAccountRequestAndExpiry(t *testing.T) {
	t.Parallel()
	srv, requests := newGenerateServer(t, func(_ int, request recordedGenerateRequest) any {
		if request.Customer.Account.Type != "DYNAMIC" {
			t.Fatalf("account type = %q", request.Customer.Account.Type)
		}
		if request.Customer.Account.Expiry.Hours != 2 {
			t.Fatalf("expiry hours = %d", request.Customer.Account.Expiry.Hours)
		}
		if request.Order.Amount != "1234.56" || request.Order.Currency != "NGN" {
			t.Fatalf("order amount/currency = %q/%q", request.Order.Amount, request.Order.Currency)
		}
		if request.Order.Description != "Order payment" || request.Order.Country != "NG" {
			t.Fatalf("order = %+v", request.Order)
		}
		if request.Transaction.Reference != "PAY-REF-1" || request.Customer.Account.Name != "Xego shop" {
			t.Fatalf("unexpected request: %+v", request)
		}
		return map[string]any{
			"transaction": map[string]any{"reference": "PAY-REF-1", "linkingreference": "LINK-DYN-1"},
			"order":       map[string]any{"amount": "1234.56", "currency": "NGN"},
			"customer": map[string]any{"account": map[string]any{
				"number": "2229775117", "bank": "UBN", "name": "XEGO SHOP", "type": "DYNAMIC",
				"expiry": map[string]any{"date": "2026-12-23 12:00:00 +0000"},
			}},
			"code": "S20", "message": "Successful",
		}
	})
	client := New(testClientOptions(srv.URL))
	client.expiryHours = 2
	account, err := client.GenerateDynamicAccount(context.Background(), DynamicAccountRequest{
		Reference: "PAY-REF-1", AccountName: "Xego shop", AmountKobo: 123_456,
		Currency: "ngn", Description: "Order payment", ExpiryHours: 2,
	})
	if err != nil {
		t.Fatalf("generate dynamic: %v", err)
	}
	if len(*requests) != 1 {
		t.Fatalf("requests = %d", len(*requests))
	}
	wantExpiry := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if !account.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("expiry = %v, want %v", account.ExpiresAt, wantExpiry)
	}
	if account.LinkingReference != "LINK-DYN-1" || account.AccountNumber != "2229775117" {
		t.Fatalf("unexpected account: %+v", account)
	}
}

func TestGenerateDynamicAccountInvalidExpiryFallsBackToNowPlusHours(t *testing.T) {
	t.Parallel()
	srv, _ := newGenerateServer(t, func(_ int, _ recordedGenerateRequest) any {
		return map[string]any{
			"transaction": map[string]any{"reference": "PAY-REF-2", "linkingreference": "LINK-2"},
			"customer": map[string]any{"account": map[string]any{
				"number": "2229775118", "bank": "UBN", "name": "Xego", "type": "DYNAMIC",
				"expiry": map[string]any{"date": "not-a-date"},
			}},
			"code": "S20",
		}
	})
	client := New(testClientOptions(srv.URL))
	account, err := client.GenerateDynamicAccount(context.Background(), DynamicAccountRequest{
		Reference: "PAY-REF-2", AccountName: "Xego", AmountKobo: 50_000, ExpiryHours: 3,
	})
	if err != nil {
		t.Fatalf("generate dynamic: %v", err)
	}
	want := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	if !account.ExpiresAt.Equal(want) {
		t.Fatalf("fallback expiry = %v, want %v", account.ExpiresAt, want)
	}
}

func TestGenerateAccountErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		response any
		wantCode string
	}{
		{
			name:     "duplicate reference S14",
			response: map[string]any{"code": "S14", "message": "Transaction reference must be unique"},
			wantCode: "S14",
		},
		{
			name:     "invalid account type SM_42",
			response: map[string]any{"code": "SM_42", "message": "Invalid account type"},
			wantCode: "SM_42",
		},
		{
			name: "success without account number",
			response: map[string]any{
				"transaction": map[string]any{"reference": "R", "linkingreference": "L"},
				"customer":    map[string]any{"account": map[string]any{"number": ""}},
				"code":        "S20",
			},
		},
		{
			name: "success without linking reference",
			response: map[string]any{
				"transaction": map[string]any{"reference": "R"},
				"customer":    map[string]any{"account": map[string]any{"number": "222"}},
				"code":        "S20",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := newGenerateServer(t, func(_ int, _ recordedGenerateRequest) any { return tc.response })
			client := New(testClientOptions(srv.URL))
			_, err := client.GenerateDynamicAccount(context.Background(), DynamicAccountRequest{
				Reference: "R", AccountName: "Xego", AmountKobo: 10_000, ExpiryHours: 1,
			})
			if err == nil {
				t.Fatal("expected error")
			}
			if tc.wantCode != "" && !IsCode(err, tc.wantCode) {
				t.Fatalf("want code %s, got %v", tc.wantCode, err)
			}
		})
	}
}

func TestGenerateAccountRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	client := New(testClientOptions("http://127.0.0.1:1"))
	ctx := context.Background()
	if _, err := client.GenerateStaticAccount(ctx, StaticAccountRequest{AccountName: "X"}); err == nil {
		t.Fatal("expected missing reference error")
	}
	if _, err := client.GenerateStaticAccount(ctx, StaticAccountRequest{Reference: "R"}); err == nil {
		t.Fatal("expected missing account name error")
	}
	if _, err := client.GenerateDynamicAccount(ctx, DynamicAccountRequest{AccountName: "X", AmountKobo: 100, ExpiryHours: 1}); err == nil {
		t.Fatal("expected missing reference error")
	}
	if _, err := client.GenerateDynamicAccount(ctx, DynamicAccountRequest{Reference: "R", AmountKobo: 100, ExpiryHours: 1}); err == nil {
		t.Fatal("expected missing account name error")
	}
	if _, err := client.GenerateDynamicAccount(ctx, DynamicAccountRequest{Reference: "R", AccountName: "X", AmountKobo: 0, ExpiryHours: 1}); err == nil {
		t.Fatal("expected invalid amount error")
	}
	if _, err := client.GenerateDynamicAccount(ctx, DynamicAccountRequest{Reference: "R", AccountName: "X", AmountKobo: 100, ExpiryHours: 0}); err == nil {
		t.Fatal("expected invalid expiry error")
	}
}

func TestReserveStandingAccountRetriesS14WithFreshReference(t *testing.T) {
	t.Parallel()
	srv, requests := newGenerateServer(t, func(index int, request recordedGenerateRequest) any {
		if index == 0 {
			return map[string]any{"code": "S14", "message": "Transaction reference must be unique"}
		}
		return map[string]any{
			"transaction": map[string]any{"reference": request.Transaction.Reference, "linkingreference": "LINK-FRESH"},
			"customer": map[string]any{"account": map[string]any{
				"number": "2229775120", "bank": "UBN", "name": "ADA", "type": "STATIC",
			}},
			"code": "S20", "message": "Successful",
		}
	})
	client := New(testClientOptions(srv.URL))
	account, err := client.ReserveStandingAccount(context.Background(), "STAND-REF", "Ada")
	if err != nil {
		t.Fatalf("reserve standing: %v", err)
	}
	if len(*requests) != 2 {
		t.Fatalf("generate requests = %d, want 2", len(*requests))
	}
	first := (*requests)[0].Transaction.Reference
	second := (*requests)[1].Transaction.Reference
	if first != "STAND-REF" {
		t.Fatalf("first reference = %q", first)
	}
	if second == first || !strings.HasPrefix(second, "STAND-REF-") {
		t.Fatalf("retry reference = %q, want fresh reference derived from %q", second, first)
	}
	if account.AccountNumber != "2229775120" || account.BankName != "Union Bank" || account.LinkingReference != "LINK-FRESH" {
		t.Fatalf("unexpected standing account: %+v", account)
	}
}

func TestReserveStandingAccountReturnsNonS14ErrorWithoutRetry(t *testing.T) {
	t.Parallel()
	srv, requests := newGenerateServer(t, func(_ int, _ recordedGenerateRequest) any {
		return map[string]any{"code": "SM_42", "message": "Invalid account type"}
	})
	client := New(testClientOptions(srv.URL))
	_, err := client.ReserveStandingAccount(context.Background(), "STAND-REF", "Ada")
	if err == nil || IsCode(err, "S14") {
		t.Fatalf("expected SM_42 error, got %v", err)
	}
	if len(*requests) != 1 {
		t.Fatalf("generate requests = %d, want 1", len(*requests))
	}
}

func TestDecodeAPIErrorWrapping(t *testing.T) {
	t.Parallel()
	var apiErr *APIError
	err := errors.New("outer")
	if errors.As(err, &apiErr) {
		t.Fatal("plain error should not match APIError")
	}
}
