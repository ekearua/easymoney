package interswitch

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"whatsapp-payment-demo/internal/ports"
)

func TestLookupPayoutRecipient(t *testing.T) {
	t.Parallel()
	var got PayoutsLookupRequest
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/customer-lookup" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PayoutsLookupResponse{
			ID: 157, Reference: "REF-1", RecipientName: "JANE DOE",
			RecipientAccount: "0037320662", RecipientBank: "HAK", CurrencyCode: "NGN", ResponseCode: "00",
		})
	})
	c := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, PayoutsBaseURL: srv.URL})
	resp, err := c.LookupPayoutRecipient(context.Background(), PayoutsLookupRequest{
		TransactionReference: "REF-1",
		Recipient:            PayoutsRecipient{RecipientAccount: "0037320662", RecipientBank: "HAK", CurrencyCode: "NGN"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.PayoutChannel != payoutChannelBankTransfer {
		t.Fatalf("payoutChannel=%q", got.PayoutChannel)
	}
	if resp.ResponseCode != "00" || resp.RecipientName != "JANE DOE" {
		t.Fatalf("unexpected resp: %+v", resp)
	}
}

func TestCreatePayout(t *testing.T) {
	t.Parallel()
	var got PayoutsCreateRequest
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PayoutsTransaction{
			TransactionReference: "REF-2", Status: "SUCCESSFUL", ResponseCode: "00",
			RecipientName: "JANE DOE", WalletDebit: true, Amount: 150.00,
		})
	})
	c := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, PayoutsBaseURL: srv.URL, PayoutsWalletID: "wallet-1", PayoutsWalletPIN: "1234"})
	resp, err := c.CreatePayout(context.Background(), PayoutsCreateRequest{
		TransactionReference: "REF-2",
		Amount:               150.00,
		Recipient:            PayoutsRecipient{RecipientAccount: "0037320662", RecipientBank: "HAK"},
		SingleCall:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.WalletDetails.WalletID != "wallet-1" || got.WalletDetails.PIN != "1234" {
		t.Fatalf("wallet details not defaulted: %+v", got.WalletDetails)
	}
	if got.PayoutChannel != payoutChannelBankTransfer || got.CurrencyCode != payoutCurrencyNGN {
		t.Fatalf("defaults missing: %+v", got)
	}
	if !got.SingleCall {
		t.Fatal("expected singleCall true")
	}
	if resp.Status != "SUCCESSFUL" || resp.ResponseCode != "00" {
		t.Fatalf("unexpected resp: %+v", resp)
	}
}

func TestGetPayoutTransaction(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/REF-3" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PayoutsTransaction{
			TransactionReference: "REF-3", Status: "PROCESSING", ResponseCode: "09", ResponseDescription: "Processing",
		})
	})
	c := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, PayoutsBaseURL: srv.URL})
	resp, err := c.GetPayoutTransaction(context.Background(), "REF-3")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != "PROCESSING" || resp.ResponseCode != "09" {
		t.Fatalf("unexpected resp: %+v", resp)
	}
}

func TestListPayoutReceivingInstitutions(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/receiving-institutions" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Query().Get("name") != "ACCESS" {
			t.Fatalf("name query=%q", r.URL.Query().Get("name"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]PayoutsReceivingInstitution{{Code: "ABP", Name: "Access Bank PLC", NIPCode: "000014", CBNCode: "044"}})
	})
	c := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, PayoutsBaseURL: srv.URL})
	items, err := c.ListPayoutReceivingInstitutions(context.Background(), "ACCESS", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Code != "ABP" {
		t.Fatalf("unexpected items: %+v", items)
	}
}

func TestPayoutViaPayoutsAPIMapsPort(t *testing.T) {
	t.Parallel()
	var got PayoutsCreateRequest
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PayoutsTransaction{
			TransactionReference: got.TransactionReference, Status: "FAILED", ResponseCode: "53",
			ResponseDescription: "Wallet not found", WalletDebit: false,
		})
	})
	c := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, PayoutsBaseURL: srv.URL, PayoutsWalletID: "wallet-1", PayoutsWalletPIN: "1234"})
	result, err := c.Payout(context.Background(), ports.PayoutRequest{
		Reference: "ref-1", AccountName: "Jane Doe", AccountNumber: "0037320662", BankCode: "HAK", AmountKobo: 15000, Currency: "NGN",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Amount != 150.0 {
		t.Fatalf("amount=%v want 150.0", got.Amount)
	}
	if got.Recipient.RecipientAccount != "0037320662" || got.Recipient.RecipientBank != "HAK" {
		t.Fatalf("recipient mismatch: %+v", got.Recipient)
	}
	if !got.SingleCall || got.WalletDetails.WalletID != "wallet-1" {
		t.Fatalf("unexpected request: %+v", got)
	}
	if result.Status != "failed" || result.Message != "Wallet not found" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestReconcilePayoutViaPayoutsAPI(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/REF-4" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PayoutsTransaction{
			TransactionReference: "REF-4", Status: "SUCCESSFUL", ResponseCode: "00",
			ProcessingReference: "PROC-1", Amount: 150.00, CurrencyCode: "NGN",
		})
	})
	c := New(Options{ClientID: "c", ClientSecret: "s", BaseURL: srv.URL, PayoutsBaseURL: srv.URL, PayoutsWalletID: "wallet-1", PayoutsWalletPIN: "1234"})
	rec, err := c.ReconcilePayout(context.Background(), "REF-4")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != ports.PayoutReconcileSucceeded || rec.ExternalRef != "PROC-1" || rec.AmountKobo != 15000 {
		t.Fatalf("unexpected reconciliation: %+v", rec)
	}
}
