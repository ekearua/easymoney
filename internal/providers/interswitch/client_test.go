package interswitch

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"whatsapp-payment-demo/internal/ports"
)

func TestInitializeReturnsPlatformFormPageURL(t *testing.T) {
	t.Parallel()
	client := New(Options{ClientID: "cid", ClientSecret: "secret", MerchantCode: "M1000", PayItemID: "pi", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"})
	checkout, err := client.Initialize(context.Background(), ports.InitializePayment{
		Reference:   "wpd_ref",
		Email:       "demo@example.com",
		AmountKobo:  50_000,
		Currency:    "NGN",
		CallbackURL: "https://xego.test/payments/return",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "https://xego.test/checkout/interswitch/wpd_ref"
	if checkout.Reference != "wpd_ref" || checkout.URL != want {
		t.Fatalf("unexpected checkout: ref=%q url=%q want=%q", checkout.Reference, checkout.URL, want)
	}
}

func TestInitializeRequiresMerchantConfig(t *testing.T) {
	t.Parallel()
	client := New(Options{BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"})
	if _, err := client.Initialize(context.Background(), ports.InitializePayment{Reference: "r", CallbackURL: "https://xego.test/payments/return"}); err == nil {
		t.Fatal("expected error when merchant config missing")
	}
}

func TestNewPayPageBuildsRedirectForm(t *testing.T) {
	t.Parallel()
	// The form action targets the documented checkout host (the legacy sandbox
	// host serves its page scripts empty to browsers), while the requery/API
	// host stays on BaseURL.
	client := New(Options{MerchantCode: "M1000", PayItemID: "pi", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"})
	page := client.NewPayPage("wpd_ref", "demo@example.com", 50_000, "https://xego.test/payments/return")
	if page.Action != testCheckoutHost+"/collections/w/pay" {
		t.Fatalf("unexpected action %q, want the documented TEST checkout host", page.Action)
	}
	if page.MerchantCode != "M1000" || page.PayItemID != "pi" || page.TxnRef != "wpd_ref" || page.Amount != 50_000 {
		t.Fatalf("unexpected page: %#v", page)
	}
	if page.Currency != NGN || page.Mode != "TEST" {
		t.Fatalf("unexpected currency/mode: %#v", page)
	}
}

func TestNewPayPageCheckoutHostPerMode(t *testing.T) {
	t.Parallel()
	// LIVE defaults to the live newwebpay host; an explicit CheckoutBaseURL
	// wins over the per-mode default in either mode.
	testClient := New(Options{MerchantCode: "M1000", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"})
	if got := testClient.NewPayPage("r", "e@example.com", 100, "https://x.test/return").Action; got != testCheckoutHost+payPath {
		t.Fatalf("TEST action %q, want %q", got, testCheckoutHost+payPath)
	}
	liveClient := New(Options{MerchantCode: "M1000", BaseURL: "https://webpay.interswitchng.com", Mode: "LIVE"})
	if got := liveClient.NewPayPage("r", "e@example.com", 100, "https://x.test/return").Action; got != liveCheckoutHost+payPath {
		t.Fatalf("LIVE action %q, want %q", got, liveCheckoutHost+payPath)
	}
	override := New(Options{MerchantCode: "M1000", BaseURL: "https://sandbox.interswitchng.com", CheckoutBaseURL: "https://checkout.example.com", Mode: "TEST"})
	if got := override.NewPayPage("r", "e@example.com", 100, "https://x.test/return").Action; got != "https://checkout.example.com"+payPath {
		t.Fatalf("override action %q", got)
	}
}

func TestVirtualAccountHostDefaultsPerModeAndSupportsOverride(t *testing.T) {
	t.Parallel()
	testClient := New(Options{Mode: "TEST"})
	if got := testClient.virtualAccountBaseURL; got != testVirtualAccountHost {
		t.Fatalf("TEST virtual-account host = %q, want %q", got, testVirtualAccountHost)
	}
	liveClient := New(Options{Mode: "LIVE"})
	if got := liveClient.virtualAccountBaseURL; got != liveVirtualAccountHost {
		t.Fatalf("LIVE virtual-account host = %q, want %q", got, liveVirtualAccountHost)
	}
	const override = "https://virtual-account.example.test"
	overridden := New(Options{Mode: "LIVE", VirtualAccountBaseURL: override + "/"})
	if got := overridden.virtualAccountBaseURL; got != override {
		t.Fatalf("virtual-account host override = %q, want %q", got, override)
	}
}

func TestVerifySendsInterswitchAuthAndNormalizesRequery(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/collections/api/v1/gettransaction.json" || r.Method != http.MethodGet {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("merchantcode") != "M1000" || r.Form.Get("transactionreference") != "wpd_ref" || r.Form.Get("amount") != "50000" {
			t.Fatalf("unexpected query: %v", r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") == "" || r.Header.Get("Timestamp") == "" || r.Header.Get("Nonce") == "" || r.Header.Get("Signature") == "" {
			t.Fatalf("missing InterswitchAuth headers")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Amount":50000,"ResponseCode":"00","ResponseDescription":"Approved","MerchantReference":"wpd_ref"}`))
	}))
	defer server.Close()

	verification, err := New(Options{ClientID: "cid", ClientSecret: "secret", MerchantCode: "M1000", BaseURL: server.URL, Mode: "TEST"}).Verify(context.Background(), "wpd_ref", 50_000)
	if err != nil {
		t.Fatal(err)
	}
	if verification.Status != "success" || verification.AmountKobo != 50_000 || verification.Channel != "card" || verification.Domain != "test" {
		t.Fatalf("unexpected verification: %#v", verification)
	}
}

func TestVerifyRejectsNon2xx(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ResponseCode":"91","ResponseDescription":"Invalid credentials"}`))
	}))
	defer server.Close()
	if _, err := New(Options{ClientID: "cid", ClientSecret: "secret", MerchantCode: "M1000", BaseURL: server.URL, Mode: "TEST"}).Verify(context.Background(), "wpd_ref", 50_000); err == nil {
		t.Fatal("expected error on non-2xx requery")
	}
}

func TestVerifyRejectsEmptyResponse(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	if _, err := New(Options{ClientID: "cid", ClientSecret: "secret", MerchantCode: "M1000", BaseURL: server.URL, Mode: "TEST"}).Verify(context.Background(), "wpd_ref", 50_000); err == nil {
		t.Fatal("expected error on empty requery response")
	}
}

func TestValidateWebhookParsesNotification(t *testing.T) {
	t.Parallel()
	body := []byte(`{"event":"TRANSACTION.COMPLETED","uuid":"ref-123","timestamp":1594646111460,"data":{"merchantReference":"wpd_ref","responseCode":"00","responseDescription":"Approved by Financial Institution","amount":50000,"currencyCode":"566"}}`)
	mac := webhookSignature("whsec", body)
	event, err := New(Options{ClientID: "cid", WebhookSecret: "whsec", MerchantCode: "M1000", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"}).ValidateWebhook(body, mac)
	if err != nil {
		t.Fatal(err)
	}
	if event.Reference != "wpd_ref" || event.Event != "TRANSACTION.COMPLETED" {
		t.Fatalf("unexpected event: %#v", event)
	}
}

func TestValidateWebhookRejectsInvalidSignature(t *testing.T) {
	t.Parallel()
	body := []byte(`{"event":"TRANSACTION.COMPLETED","uuid":"ref-123","timestamp":1,"data":{"merchantReference":"wpd_ref","responseCode":"00"}}`)
	if _, err := New(Options{ClientID: "cid", WebhookSecret: "whsec", MerchantCode: "M1000", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"}).ValidateWebhook(body, "deadbeef"); err == nil {
		t.Fatal("invalid signature should be rejected")
	}
}

func TestValidateWebhookRejectsMissingSignature(t *testing.T) {
	t.Parallel()
	body := []byte(`{"event":"TRANSACTION.COMPLETED","uuid":"ref-123","timestamp":1,"data":{"merchantReference":"wpd_ref","responseCode":"00"}}`)
	if _, err := New(Options{ClientID: "cid", WebhookSecret: "whsec", MerchantCode: "M1000", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"}).ValidateWebhook(body, ""); err == nil {
		t.Fatal("unsigned webhook should be rejected")
	}
}

func TestValidateWebhookRejectsMissingSecret(t *testing.T) {
	t.Parallel()
	client := New(Options{ClientID: "cid", ClientSecret: "secret", MerchantCode: "M1000", BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"})
	body := []byte(`{"event":"TRANSACTION.COMPLETED","uuid":"ref-123","timestamp":1,"data":{"merchantReference":"wpd_ref","responseCode":"00"}}`)
	if _, err := client.ValidateWebhook(body, "whatever"); err == nil {
		t.Fatal("missing webhook secret should be rejected")
	}
}

func TestInterswitchStatusNormalization(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input  string
		status string
	}{
		{"00", "success"},
		{"10", "success"},
		{"11", "success"},
		{"01", "failed"},
		{"05", "failed"},
		{"06", "failed"},
		{"51", "failed"},
		{"54", "failed"},
		{"91", "failed"},
		{"z1", "failed"},
		{"Z5", "failed"},
		{"X03", "failed"},
		{"17", "abandoned"},
		{"Z6", "abandoned"},
		{"Z69", "abandoned"},
		{"09", "pending"},
		{"S0", "pending"},
		{"Z61", "pending"},
		{"Z70", "pending"},
		{"T0", "pending"},
		{"unknown", "pending"},
		{"", "pending"},
	}
	for _, tc := range tests {
		if got, _ := interswitchStatus(tc.input); got != tc.status {
			t.Errorf("interswitchStatus(%q) status = %q, want %q", tc.input, got, tc.status)
		}
	}
	if _, message := interswitchStatus("51"); message != "Insufficient funds" {
		t.Errorf("interswitchStatus(51) message = %q, want %q", message, "Insufficient funds")
	}
	if _, message := interswitchStatus("54"); message != "Card has expired" {
		t.Errorf("interswitchStatus(54) message = %q, want %q", message, "Card has expired")
	}
	if _, message := interswitchStatus("01"); message == "" {
		t.Error("interswitchStatus(01) message is empty, want the generic bank decline")
	}
	if _, message := interswitchStatus("00"); message != "Payment approved" {
		t.Errorf("interswitchStatus(00) message = %q, want %q", message, "Payment approved")
	}
	if _, message := interswitchStatus("42"); message == "" {
		t.Error("interswitchStatus(42) message is empty, want the generic bank decline")
	}
	if _, message := interswitchStatus("Q99"); message != "" {
		t.Errorf("interswitchStatus(Q99) message = %q, want empty", message)
	}
}

func TestOriginFromCallback(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"https://xego.test/payments/return", "https://xego.test"},
		{"https://xego.test/payments/return/", "https://xego.test"},
		{"https://xego.test", "https://xego.test"},
	}
	for _, tc := range tests {
		if got := originFromCallback(tc.in); got != tc.want {
			t.Errorf("originFromCallback(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSignatureIsDeterministic(t *testing.T) {
	t.Parallel()
	endpoint := "/collections/api/v1/gettransaction.json?merchantcode=M1000&transactionreference=wpd_ref"
	clientID, secret, method := "cid", "secret", "GET"
	s1 := interswitchSignature(clientID, secret, method, endpoint, 12345, "nonce")
	s2 := interswitchSignature(clientID, secret, method, endpoint, 12345, "nonce")
	if s1 != s2 {
		t.Fatalf("signature not deterministic: %q vs %q", s1, s2)
	}
	if _, err := base64.StdEncoding.DecodeString(s1); err != nil {
		t.Fatalf("signature not base64: %v", err)
	}
}

func webhookSignature(secret string, body []byte) string {
	h := hmac.New(sha512.New, []byte(secret))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// OAuth token (Passport) hosts are fixed per environment: sandbox/test uses
// passport-sandbox.interswitchng.com and live uses passport.interswitchng.com.
// An explicit TokenURL override still wins.
func TestTokenURLUsesPassportHostPerMode(t *testing.T) {
	client := New(Options{BaseURL: "https://sandbox.interswitchng.com", Mode: "TEST"})
	if got, want := client.token.tokenURL, "https://passport-sandbox.interswitchng.com/passport/oauth/token"; got != want {
		t.Fatalf("sandbox token URL = %q, want %q", got, want)
	}
	// The QA API host used for VTU calls is not a token issuer; TEST mode must
	// still mint tokens on the sandbox Passport host.
	client = New(Options{BaseURL: "https://qa.interswitchng.com", Mode: "TEST"})
	if got, want := client.token.tokenURL, "https://passport-sandbox.interswitchng.com/passport/oauth/token"; got != want {
		t.Fatalf("QA/test token URL = %q, want %q", got, want)
	}
	client = New(Options{BaseURL: "https://webpay.live.interswitchng.com", Mode: "LIVE"})
	if got, want := client.token.tokenURL, "https://passport.interswitchng.com/passport/oauth/token"; got != want {
		t.Fatalf("live token URL = %q, want %q", got, want)
	}
	client = New(Options{BaseURL: srv(), TokenURL: "https://passport.example.com/oauth/token"})
	if got, want := client.token.tokenURL, "https://passport.example.com/oauth/token"; got != want {
		t.Fatalf("explicit token URL = %q, want %q", got, want)
	}
}

func TestTransferBaseURLUsesQuicktellerHostPerMode(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want string
	}{
		{name: "test uses QA", mode: "TEST", want: testTransferHost},
		{name: "live uses Orion", mode: "LIVE", want: "https://orion.interswitchng.com/quicktellerservice/api/v5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := New(Options{Mode: tt.mode})
			if client.transferBaseURL != tt.want {
				t.Fatalf("transfer base URL = %q, want %q", client.transferBaseURL, tt.want)
			}
		})
	}

	override := "https://quickteller.example.test/api/v5"
	client := New(Options{Mode: "LIVE", TransferBaseURL: override})
	if client.transferBaseURL != override {
		t.Fatalf("explicit transfer base URL = %q, want %q", client.transferBaseURL, override)
	}
}

func srv() string { return "https://api.example.com" }
