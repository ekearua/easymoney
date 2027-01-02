package app

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"whatsapp-payment-demo/internal/config"
)

// TestNewInterswitchClientsKeepCredentialPairsSeparate pins the credential
// split at the composition root: card requery/payment collections sign with
// INTERSWITCH_QUICKTELLER_CLIENT_ID/SECRET, while Quickteller v5 calls use the
// existing INTERSWITCH_CLIENT_ID/SECRET pair and its own OAuth token.
func TestNewInterswitchClientsKeepCredentialPairsSeparate(t *testing.T) {
	var paymentAuth, quicktellerTokenAuth, quicktellerAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collections/api/v1/gettransaction.json":
			paymentAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Amount":50000,"MerchantReference":"pair-test","PaymentReference":"pair-test","ResponseCode":"00"}`)
		case "/passport/oauth/token":
			quicktellerTokenAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"quickteller-token","token_type":"Bearer","expires_in":3600}`)
		case "/services/categories":
			quicktellerAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"BillerCategories":[],"ResponseCode":"90000","ResponseCodeGrouping":"SUCCESSFUL"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	payment, quickteller := newInterswitchClients(config.Config{
		InterswitchPaymentClientID:     "payments-id",
		InterswitchPaymentClientSecret: "payments-secret",
		InterswitchClientID:            "quickteller-id",
		InterswitchClientSecret:        "quickteller-secret",
		InterswitchBaseURL:             server.URL,
		InterswitchTokenURL:            server.URL + "/passport/oauth/token",
		InterswitchTransferBaseURL:     server.URL,
		InterswitchPaymentMerchantCode: "M1000",
		InterswitchPaymentPayItemID:    "pi",
		InterswitchCheckoutMode:        "TEST",
	})

	payPage := payment.NewPayPage("pair-test", "payer@example.com", 50_000, "https://example.com/payments/return")
	if payPage.MerchantCode != "M1000" || payPage.PayItemID != "pi" {
		t.Fatalf("payment page merchant/pay item = %q/%q, want M1000/pi", payPage.MerchantCode, payPage.PayItemID)
	}
	if _, err := payment.Verify(context.Background(), "pair-test", 50_000); err != nil {
		t.Fatalf("payment requery: %v", err)
	}
	wantPayment := "InterswitchAuth " + base64.StdEncoding.EncodeToString([]byte("payments-id"))
	if paymentAuth != wantPayment {
		t.Fatalf("payment Authorization = %q, want %q", paymentAuth, wantPayment)
	}

	if _, err := quickteller.GetVTUCategories(context.Background()); err != nil {
		t.Fatalf("Quickteller categories: %v", err)
	}
	wantToken := "Basic " + base64.StdEncoding.EncodeToString([]byte("quickteller-id:quickteller-secret"))
	if quicktellerTokenAuth != wantToken {
		t.Fatalf("Quickteller token Authorization = %q, want %q", quicktellerTokenAuth, wantToken)
	}
	if quicktellerAuth != "Bearer quickteller-token" {
		t.Fatalf("Quickteller request Authorization = %q, want Bearer quickteller-token", quicktellerAuth)
	}
}
