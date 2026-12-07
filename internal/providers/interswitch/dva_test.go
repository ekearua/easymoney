package interswitch

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"whatsapp-payment-demo/internal/ports"
)

func TestTransferCreatesVirtualAccount(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != virtualAccountPath || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(virtualAccountResponse{
			AccountNumber:        "4460741408",
			AccountName:          "Xego transaction",
			BankName:             "WEMA",
			Amount:               50_000,
			TransactionReference: "tx-ref-123",
			ResponseCode:         "Z0",
			ValidityPeriodMins:   30,
		})
	})

	client := New(Options{
		ClientID:              "cid",
		ClientSecret:          "secret",
		MerchantCode:          "M1000",
		PayItemID:             "pi",
		BaseURL:               srv.URL,
		VirtualAccountBaseURL: srv.URL,
		TerminalID:            "TD",
	})
	instruction, err := client.Transfer(context.Background(), InitializePaymentFixture())
	if err != nil {
		t.Fatal(err)
	}
	if instruction.AccountNumber != "4460741408" {
		t.Fatalf("unexpected account number %q", instruction.AccountNumber)
	}
	if instruction.BankName != "WEMA" || instruction.Reference != "tx-ref-123" {
		t.Fatalf("unexpected instruction: %+v", instruction)
	}
	if instruction.ValidityMins != 30 {
		t.Fatalf("expected 30m validity")
	}
	if time.Until(instruction.ExpiresAt) < 29*time.Minute {
		t.Fatalf("expected expiry near 30m from now")
	}
}

func TestTransferRejectsEmptyConfig(t *testing.T) {
	t.Parallel()
	client := New(Options{BaseURL: "http://localhost", Mode: "TEST"})
	if _, err := client.Transfer(context.Background(), InitializePaymentFixture()); err == nil {
		t.Fatal("expected error for empty merchant config")
	}
}

func TestTransferServerErrorCode(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(virtualAccountResponse{ResponseCode: "X0"})
	})
	client := New(Options{ClientID: "c", ClientSecret: "s", MerchantCode: "M", PayItemID: "pi", BaseURL: srv.URL, VirtualAccountBaseURL: srv.URL, TerminalID: "TD"})
	_, err := client.Transfer(context.Background(), InitializePaymentFixture())
	if err == nil {
		t.Fatal("expected error for empty account number")
	}
}

func TestVerifyDynamicTransferUsesDedicatedStatusEndpoint(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		response   dynamicTransferStatusResponse
		wantStatus string
		wantAmount int64
	}{
		{
			name: "unpaid account remains pending",
			response: dynamicTransferStatusResponse{
				ResponseCode: "Z0", ResponseDescription: "Transaction not Completed",
				TransactionReference: "145300000001",
			},
			wantStatus: "pending",
		},
		{
			name: "unknown outcome remains pending",
			response: dynamicTransferStatusResponse{
				ResponseCode: "X9", ResponseDescription: "Unrecognized provider outcome",
				TransactionReference: "145300000001",
			},
			wantStatus: "pending",
		},
		{
			name: "confirmed transfer succeeds",
			response: dynamicTransferStatusResponse{
				ResponseCode: "00", ResponseDescription: "Approved by Financial Institution",
				TransactionReference: "145300000001", ChannelTransactionReference: "channel-ref",
				Amount: 50_000, RemittanceAmount: 49_000, CustomerName: "Test Customer",
			},
			wantStatus: "success", wantAmount: 50_000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != virtualAccountPath {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if got := r.URL.Query().Get("merchantCode"); got != "MX6072" {
					t.Fatalf("merchantCode = %q, want MX6072", got)
				}
				if got := r.URL.Query().Get("transactionReference"); got != "145300000001" {
					t.Fatalf("transactionReference = %q", got)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer test-access-token" {
					t.Fatalf("Authorization = %q, want Bearer token", got)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.response)
			})
			client := New(Options{
				ClientID: "cid", ClientSecret: "secret", MerchantCode: "MX6072",
				BaseURL: srv.URL, VirtualAccountBaseURL: srv.URL, TerminalID: "TD",
			})
			verification, err := client.VerifyDynamicTransfer(context.Background(), "145300000001", 50_000)
			if err != nil {
				t.Fatal(err)
			}
			if verification.Status != tc.wantStatus || verification.AmountKobo != tc.wantAmount {
				t.Fatalf("unexpected verification: %+v", verification)
			}
			if verification.Channel != "bank_transfer" || verification.Reference != "145300000001" {
				t.Fatalf("unexpected verification context: %+v", verification)
			}
		})
	}
}

func InitializePaymentFixture() ports.InitializePayment {
	return ports.InitializePayment{
		Reference:   "wpd_ref",
		Email:       "demo@example.com",
		AmountKobo:  50_000,
		Currency:    "NGN",
		CallbackURL: "https://xego.test/payments/return",
		Metadata:    map[string]string{"merchant_slug": "Shop"},
	}
}
