package app

// TestUnionBankWebhook proves the Union Bank VAS webhook rail end to end
// through the real HTTP route, real store, and real Union Bank client against
// a fake bank API:
//
//   - an encrypted dynamic-account notification never settles on its own; the
//     payment succeeds only after the server-side status requery by the stored
//     linking reference (not the merchant payment reference) confirms code 00;
//   - a replay of the same notification is acknowledged 200 without another
//     status query;
//   - a pending status item leaves the payment pending, never succeeded;
//   - an encrypted static-account notification records and verifies a standing
//     credit exactly once, and an unconfirmed one stays pending until the
//     worker reconciliation confirms it;
//   - unknown accounts and accounts owned by another provider are acknowledged
//     and ignored, and an undecryptable body is rejected and recorded;
//   - Interswitch standing-credit ingest still works while UNIONBANK is the
//     selected bank-transfer DVA rail.
//
//	TEST_DATABASE_URL=postgres://... go test ./internal/app/ -run TestUnionBankWebhook -v

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/providers/interswitch"
	unionbankprovider "whatsapp-payment-demo/internal/providers/unionbank"
	"whatsapp-payment-demo/internal/ratelimit"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

const (
	unionBankTestPublicKey  = "test-unionbank-public-key"
	unionBankTestPrivateKey = "0123456789abcdef" // 16 raw UTF-8 bytes: AES-128 + auth
)

type unionBankFakeTransaction struct {
	AccountNumber     string
	LinkingReference  string
	ExternalReference string
	Amount            string
	Currency          string
	Code              string
}

type unionBankFakeAPI struct {
	t            *testing.T
	server       *httptest.Server
	mu           sync.Mutex
	authCalls    int
	queries      []url.Values
	byIdentifier map[string]unionBankFakeTransaction
}

func newUnionBankFakeAPI(t *testing.T) *unionBankFakeAPI {
	t.Helper()
	api := &unionBankFakeAPI{
		t:            t,
		byIdentifier: map[string]unionBankFakeTransaction{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ubn-pwbt-mw/v1/merchant/authenticate", api.handleAuthenticate)
	mux.HandleFunc("/ubn-pwbt-mw/v1/merchant/account/transaction", api.handleTransactions)
	api.server = httptest.NewServer(mux)
	t.Cleanup(api.server.Close)
	return api
}

func (a *unionBankFakeAPI) handleAuthenticate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var credentials struct {
		PublicKey  string `json:"publickey"`
		PrivateKey string `json:"privatekey"`
	}
	if err := json.NewDecoder(r.Body).Decode(&credentials); err != nil {
		http.Error(w, "invalid credentials", http.StatusBadRequest)
		return
	}
	if credentials.PublicKey != unionBankTestPublicKey || credentials.PrivateKey != unionBankTestPrivateKey {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	a.mu.Lock()
	a.authCalls++
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"code":"00","message":"Success","access_token":"test-token","expires_in":1800}`))
}

func (a *unionBankFakeAPI) handleTransactions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		http.Error(w, `{"code":"S1","message":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	a.mu.Lock()
	a.queries = append(a.queries, cloneURLValues(query))
	identifier := strings.TrimSpace(query.Get("linkingreference"))
	if identifier == "" {
		identifier = strings.TrimSpace(query.Get("externalreference"))
	}
	if identifier == "" {
		identifier = strings.TrimSpace(query.Get("accountnumber"))
	}
	item, found := a.byIdentifier[identifier]
	a.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if !found {
		_, _ = w.Write([]byte(`{"code":"S404","message":"No Data Found","transactions":[],"_metadata":{"page":1,"perpage":25,"pagecount":0,"totalcount":0}}`))
		return
	}
	payload := map[string]any{
		"code":    "SUCCESS",
		"message": "Transaction fetched",
		"_metadata": map[string]int{
			"page": 1, "perpage": 25, "pagecount": 1, "totalcount": 1,
		},
		"transactions": []map[string]any{{
			"transaction": map[string]string{
				"reference":         "TX-" + item.LinkingReference,
				"linkingreference":  item.LinkingReference,
				"externalreference": item.ExternalReference,
				"date":              "2026-12-23 10:00:00 +0000",
			},
			"order": map[string]string{
				"amount":      item.Amount,
				"description": "Union Bank test payment",
				"currency":    item.Currency,
			},
			"customer": map[string]any{
				"account": map[string]string{
					"number":              item.AccountNumber,
					"bank":                "Union Bank",
					"name":                "Xego Test",
					"senderbankcode":      "011",
					"senderbankname":      "First Bank",
					"senderaccountnumber": "0123456789",
					"sendername":          "Test Sender",
				},
			},
			"code":    item.Code,
			"message": "Transaction processed",
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		a.t.Errorf("marshal fake transaction response: %v", err)
		http.Error(w, "encode response", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(raw)
}

func (a *unionBankFakeAPI) setTransaction(identifier string, item unionBankFakeTransaction) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byIdentifier[identifier] = item
}

func (a *unionBankFakeAPI) querySnapshot() []url.Values {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]url.Values, len(a.queries))
	for i, query := range a.queries {
		out[i] = cloneURLValues(query)
	}
	return out
}

func cloneURLValues(in url.Values) url.Values {
	out := make(url.Values, len(in))
	for key, values := range in {
		out[key] = append([]string(nil), values...)
	}
	return out
}

func (a *unionBankFakeAPI) queryCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.queries)
}

func newUnionBankWebhookApp(t *testing.T, repository *store.Store, cfg config.Config, api *unionBankFakeAPI) (*App, *httptest.Server) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	unionBankClient := unionbankprovider.New(unionbankprovider.Options{
		BaseURL:      api.server.URL,
		PathPrefix:   "/ubn-pwbt-mw",
		PublicKey:    unionBankTestPublicKey,
		PrivateKey:   unionBankTestPrivateKey,
		ExpiryHours:  1,
		Instructions: repository,
	})
	gateways := map[string]ports.PaymentGateway{
		service.ProviderInterswitch:  &simGateway{store: repository},
		service.ProviderBankTransfer: unionBankClient,
	}
	payments := service.NewPaymentService(cfg, repository, gateways, service.NewProviderRouter(gateways, logger), logger)
	a := &App{
		cfg: cfg, logger: logger, store: repository,
		payments:  payments,
		unionbank: unionBankClient,
		interswitch: interswitch.New(interswitch.Options{
			MerchantCode: "M1000", PayItemID: "pi",
			BaseURL:       "https://sandbox.interswitchng.com",
			Mode:          "TEST",
			WebhookSecret: standingCreditWebhookSecret,
		}),
		rateLimiter: ratelimit.NewMemory(),
	}
	srv := httptest.NewServer(a.routes())
	t.Cleanup(srv.Close)
	return a, srv
}

func encryptUnionBankNotification(t *testing.T, plaintext []byte) []byte {
	t.Helper()
	key := []byte(unionBankTestPrivateKey)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	iv := []byte("0123456789abcdef")
	padding := aes.BlockSize - len(plaintext)%aes.BlockSize
	padded := append(append([]byte{}, plaintext...), bytes.Repeat([]byte{byte(padding)}, padding)...)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)
	combined := append(append([]byte{}, iv...), ciphertext...)
	return []byte(base64.StdEncoding.EncodeToString(combined))
}

func unionBankNotificationPlaintext(t *testing.T, externalReference, accountNumber, accountType, amount, currency string) []byte {
	t.Helper()
	payload := map[string]any{
		"transaction": map[string]string{"externalreference": externalReference},
		"order": map[string]string{
			"description": "Union Bank test payment",
			"status":      "PAID",
			"amount":      amount,
			"currency":    currency,
			"amountpaid":  amount,
		},
		"customer": map[string]any{
			"account": map[string]string{
				"number":              accountNumber,
				"bank":                "UBN",
				"senderbankcode":      "011",
				"senderbankname":      "First Bank",
				"type":                accountType,
				"senderaccountnumber": "0123456789",
				"sendername":          "Test Sender",
			},
		},
		"code":    "00",
		"message": "Successful",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal notification plaintext: %v", err)
	}
	return raw
}

func postUnionBankWebhook(t *testing.T, srv *httptest.Server, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/unionbank", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build unionbank webhook request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post unionbank webhook: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func findWebhookDelivery(t *testing.T, ctx context.Context, repository *store.Store, eventKey string) store.WebhookView {
	t.Helper()
	rows, err := repository.ListWebhooks(ctx, 500)
	if err != nil {
		t.Fatalf("list webhooks: %v", err)
	}
	for _, row := range rows {
		if row.EventKey == eventKey {
			return row
		}
	}
	t.Fatalf("webhook delivery %q not found among %d rows", eventKey, len(rows))
	return store.WebhookView{}
}

func TestUnionBankWebhook(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set TEST_DATABASE_URL to run the Union Bank webhook test against a real PostgreSQL")
	}
	if testing.Short() {
		t.Skip("skipping DB-gated Union Bank webhook test in short mode")
	}
	ctx := context.Background()
	repository, err := store.Open(ctx, simTestDBURL(t, base))
	if err != nil {
		t.Fatal(err)
	}
	defer repository.Close()
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repository.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		AppName: "Xego", BaseURL: "https://demo.xego.ng",
		PaymentMinKobo: 10_000, PaymentMaxKobo: 1_000_000_000,
		RateLimitWebhooksPerMinute: 6000, RateLimitPublicPerMinute: 6000,
		BankTransferMode:         "unionbank",
		MonitorStructuringWindow: time.Hour, MonitorStructuringCount: 3, MonitorStructuringFloor: 100_000,
	}
	api := newUnionBankFakeAPI(t)
	application, srv := newUnionBankWebhookApp(t, repository, cfg, api)
	merchant, err := repository.MerchantBySlug(ctx, "lagos-lunchbox")
	if err != nil {
		t.Fatal(err)
	}

	seq := time.Now().UnixNano() % 100_000
	nextNumber := func() int64 {
		seq++
		return seq
	}
	newAccount := func() string {
		return fmt.Sprintf("2229%06d", nextNumber()%1_000_000)
	}
	newUser := func(label string) store.User {
		t.Helper()
		phone := fmt.Sprintf("+23480%07d", nextNumber()%10_000_000)
		user, err := repository.GetOrCreateUser(ctx, phone)
		if err != nil {
			t.Fatalf("create %s user: %v", label, err)
		}
		return user
	}

	t.Run("dynamic settlement requires server requery and dedupes replays", func(t *testing.T) {
		payer := newUser("dynamic payer")
		paymentID := uuid.New()
		paymentRef := "UB-DYN-" + uuid.NewString()
		if _, err := repository.CreatePayment(ctx, domain.Payment{
			ID: paymentID, UserID: payer.ID, MerchantID: merchant.ID, AmountKobo: 125_000,
			Currency: "NGN", Status: domain.StatusInitialized, Provider: service.ProviderBankTransfer,
			ProviderReference: paymentRef, Channel: store.ChannelCheckout,
			ReceiptToken: "tok-" + uuid.NewString(), Recipient: payer.WhatsAppNumber,
		}); err != nil {
			t.Fatal(err)
		}
		account := newAccount()
		linkingRef := "LINK-" + uuid.NewString()
		if err := repository.SetVirtualAccountInstructionForProvider(ctx, paymentID, "unionbank", ports.TransferInstruction{
			AccountNumber: account, AccountName: "Xego Lagos Lunchbox", BankName: "Union Bank",
			Reference: linkingRef, ValidityMins: 60, ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		externalRef := "UB-EXT-" + uuid.NewString()
		api.setTransaction(linkingRef, unionBankFakeTransaction{
			AccountNumber: account, LinkingReference: linkingRef, ExternalReference: externalRef,
			Amount: "1250.00", Currency: "NGN", Code: "00",
		})
		body := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, externalRef, account, "DYNAMIC", "1250.00", "NGN"))
		beforeQueries := api.queryCount()
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("dynamic webhook: want 200, got %d", status)
		}
		payment, err := repository.PaymentByReference(ctx, paymentRef)
		if err != nil {
			t.Fatal(err)
		}
		if payment.Status != domain.StatusSucceeded {
			t.Fatalf("dynamic payment status = %s, want succeeded", payment.Status)
		}
		instruction, err := repository.VirtualAccountInstructionByPaymentID(ctx, paymentID)
		if err != nil {
			t.Fatal(err)
		}
		if instruction.ExternalReference != externalRef {
			t.Fatalf("stored external reference = %q, want %q", instruction.ExternalReference, externalRef)
		}
		queries := api.querySnapshot()
		if len(queries) != beforeQueries+1 {
			t.Fatalf("status queries = %d, want %d", len(queries), beforeQueries+1)
		}
		last := queries[len(queries)-1]
		if got := last.Get("linkingreference"); got != linkingRef {
			t.Fatalf("status query linkingreference = %q, want %q (query %v)", got, linkingRef, last)
		}
		if last.Get("externalreference") != "" || last.Get("accountnumber") != "" {
			t.Fatalf("dynamic requery must use only linkingreference, got %v", last)
		}

		// Byte-identical replay is acknowledged without another requery.
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("replay: want 200, got %d", status)
		}
		if got := api.queryCount(); got != len(queries) {
			t.Fatalf("replay issued another status query: count %d, want %d", got, len(queries))
		}
		// A redelivery with different bytes but the same webhook session ID is
		// also deduped by event key.
		changed := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, externalRef, account, "DYNAMIC", "1250.00", "NGN"))
		if bytes.Equal(body, changed) {
			changed = encryptUnionBankNotification(t, append(unionBankNotificationPlaintext(t, externalRef, account, "DYNAMIC", "1250.00", "NGN"), ' '))
		}
		if status := postUnionBankWebhook(t, srv, changed); status != http.StatusOK {
			t.Fatalf("same-session redelivery: want 200, got %d", status)
		}
		if got := api.queryCount(); got != len(queries) {
			t.Fatalf("same-session redelivery issued another status query: count %d, want %d", got, len(queries))
		}
	})

	t.Run("pending status never settles from webhook alone", func(t *testing.T) {
		payer := newUser("pending payer")
		paymentID := uuid.New()
		paymentRef := "UB-PENDING-" + uuid.NewString()
		if _, err := repository.CreatePayment(ctx, domain.Payment{
			ID: paymentID, UserID: payer.ID, MerchantID: merchant.ID, AmountKobo: 90_000,
			Currency: "NGN", Status: domain.StatusInitialized, Provider: service.ProviderBankTransfer,
			ProviderReference: paymentRef, Channel: store.ChannelCheckout,
			ReceiptToken: "tok-" + uuid.NewString(), Recipient: payer.WhatsAppNumber,
		}); err != nil {
			t.Fatal(err)
		}
		account := newAccount()
		linkingRef := "LINK-PENDING-" + uuid.NewString()
		if err := repository.SetVirtualAccountInstructionForProvider(ctx, paymentID, "unionbank", ports.TransferInstruction{
			AccountNumber: account, AccountName: "Xego Lagos Lunchbox", BankName: "Union Bank",
			Reference: linkingRef, ValidityMins: 60, ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		externalRef := "UB-EXT-PENDING-" + uuid.NewString()
		api.setTransaction(linkingRef, unionBankFakeTransaction{
			AccountNumber: account, LinkingReference: linkingRef, ExternalReference: externalRef,
			Amount: "900.00", Currency: "NGN", Code: "S10",
		})
		body := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, externalRef, account, "DYNAMIC", "900.00", "NGN"))
		beforeQueries := api.queryCount()
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("pending webhook: want 200, got %d", status)
		}
		payment, err := repository.PaymentByReference(ctx, paymentRef)
		if err != nil {
			t.Fatal(err)
		}
		if payment.Status != domain.StatusPending {
			t.Fatalf("pending payment status = %s, want pending (webhook must not settle)", payment.Status)
		}
		if got := api.queryCount(); got != beforeQueries+1 {
			t.Fatalf("pending requery count = %d, want %d", got, beforeQueries+1)
		}
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("pending replay: want 200, got %d", status)
		}
		if got := api.queryCount(); got != beforeQueries+1 {
			t.Fatalf("pending replay issued another query: count %d, want %d", got, beforeQueries+1)
		}
	})

	t.Run("static credit verifies and applies once", func(t *testing.T) {
		user := newUser("static payer")
		if _, err := repository.EnsureStandingAccount(ctx, user.ID); err != nil {
			t.Fatal(err)
		}
		account := newAccount()
		providerRef := "UB-STATIC-PROV-" + uuid.NewString()
		if err := repository.MarkStandingAccountProvisioned(ctx, user.ID, account, "Xego Static Payer", "Union Bank", "unionbank", providerRef); err != nil {
			t.Fatal(err)
		}
		wallet, err := repository.EnsureUserWallet(ctx, user.ID, "Static payer wallet")
		if err != nil {
			t.Fatal(err)
		}
		balance := func() int64 {
			t.Helper()
			got, err := repository.WalletBalance(ctx, wallet.ID)
			if err != nil {
				t.Fatalf("wallet balance: %v", err)
			}
			return got
		}
		externalRef := "UB-STATIC-EXT-" + uuid.NewString()
		api.setTransaction(externalRef, unionBankFakeTransaction{
			AccountNumber: account, LinkingReference: "LINK-STATIC-" + uuid.NewString(),
			ExternalReference: externalRef, Amount: "2500.00", Currency: "NGN", Code: "00",
		})
		body := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, externalRef, account, "STATIC", "2500.00", "NGN"))
		beforeQueries := api.queryCount()
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("static webhook: want 200, got %d", status)
		}
		if got := balance(); got != 250_000 {
			t.Fatalf("static wallet balance = %d, want 250000", got)
		}
		queries := api.querySnapshot()
		if len(queries) != beforeQueries+1 {
			t.Fatalf("static status queries = %d, want %d", len(queries), beforeQueries+1)
		}
		last := queries[len(queries)-1]
		if got := last.Get("externalreference"); got != externalRef {
			t.Fatalf("static status query externalreference = %q, want %q (query %v)", got, externalRef, last)
		}
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("static replay: want 200, got %d", status)
		}
		if got := balance(); got != 250_000 {
			t.Fatalf("static replay credited again: balance = %d", got)
		}
		if got := api.queryCount(); got != len(queries) {
			t.Fatalf("static replay issued another status query: count %d, want %d", got, len(queries))
		}
	})

	t.Run("pending static credit reconciles only after confirmation", func(t *testing.T) {
		user := newUser("static reconcile payer")
		if _, err := repository.EnsureStandingAccount(ctx, user.ID); err != nil {
			t.Fatal(err)
		}
		account := newAccount()
		if err := repository.MarkStandingAccountProvisioned(ctx, user.ID, account, "Xego Static Payer", "Union Bank", "unionbank", "UB-STATIC-PROV-"+uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		wallet, err := repository.EnsureUserWallet(ctx, user.ID, "Static reconcile wallet")
		if err != nil {
			t.Fatal(err)
		}
		externalRef := "UB-STATIC-PENDING-" + uuid.NewString()
		body := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, externalRef, account, "STATIC", "100.00", "NGN"))
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusOK {
			t.Fatalf("pending static webhook: want 200, got %d", status)
		}
		if got, err := repository.WalletBalance(ctx, wallet.ID); err != nil || got != 0 {
			t.Fatalf("unverified static credit must not post, balance=%d err=%v", got, err)
		}
		api.setTransaction(externalRef, unionBankFakeTransaction{
			AccountNumber: account, LinkingReference: "LINK-STATIC-" + uuid.NewString(),
			ExternalReference: externalRef, Amount: "100.00", Currency: "NGN", Code: "00",
		})
		application.reconcilePendingStandingCredits(ctx)
		if got, err := repository.WalletBalance(ctx, wallet.ID); err != nil || got != 10_000 {
			t.Fatalf("reconciled static credit balance=%d err=%v, want 10000", got, err)
		}
		beforeQueries := api.queryCount()
		application.reconcilePendingStandingCredits(ctx)
		if got, err := repository.WalletBalance(ctx, wallet.ID); err != nil || got != 10_000 {
			t.Fatalf("second reconciliation changed balance=%d err=%v, want 10000", got, err)
		}
		if got := api.queryCount(); got != beforeQueries {
			t.Fatalf("second reconciliation queried the bank again: count %d, want %d", got, beforeQueries)
		}
	})

	t.Run("unknown and other-provider accounts are ignored", func(t *testing.T) {
		user := newUser("other provider payer")
		if _, err := repository.EnsureStandingAccount(ctx, user.ID); err != nil {
			t.Fatal(err)
		}
		account := newAccount()
		if err := repository.MarkStandingAccountProvisioned(ctx, user.ID, account, "Xego Interswitch Payer", "Providus Bank", "interswitch", "ISW-PROV-"+uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		wallet, err := repository.EnsureUserWallet(ctx, user.ID, "Other provider wallet")
		if err != nil {
			t.Fatal(err)
		}
		beforeQueries := api.queryCount()
		externalRef := "UB-OTHER-PROVIDER-" + uuid.NewString()
		mismatchBody := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, externalRef, account, "STATIC", "300.00", "NGN"))
		if status := postUnionBankWebhook(t, srv, mismatchBody); status != http.StatusOK {
			t.Fatalf("provider-mismatch webhook: want 200, got %d", status)
		}
		if got := api.queryCount(); got != beforeQueries {
			t.Fatalf("provider-mismatch webhook queried the bank: count %d, want %d", got, beforeQueries)
		}
		if got, err := repository.WalletBalance(ctx, wallet.ID); err != nil || got != 0 {
			t.Fatalf("provider-mismatch account credited wallet: balance=%d err=%v", got, err)
		}
		delivery := findWebhookDelivery(t, ctx, repository, unionBankWebhookProvider+":"+externalRef)
		if delivery.Provider != unionBankWebhookProvider || delivery.ProcessingStatus != "ignored" || !delivery.SignatureValid {
			t.Fatalf("provider-mismatch delivery = %+v, want ignored valid unionbank delivery", delivery)
		}

		unknownRef := "UB-UNKNOWN-" + uuid.NewString()
		unknownAccount := fmt.Sprintf("9999%06d", nextNumber()%1_000_000)
		unknownBody := encryptUnionBankNotification(t, unionBankNotificationPlaintext(t, unknownRef, unknownAccount, "STATIC", "200.00", "NGN"))
		if status := postUnionBankWebhook(t, srv, unknownBody); status != http.StatusOK {
			t.Fatalf("unknown-account webhook: want 200, got %d", status)
		}
		if got := api.queryCount(); got != beforeQueries {
			t.Fatalf("unknown-account webhook queried the bank: count %d, want %d", got, beforeQueries)
		}
		unknownDelivery := findWebhookDelivery(t, ctx, repository, unionBankWebhookProvider+":"+unknownRef)
		if unknownDelivery.ProcessingStatus != "ignored" {
			t.Fatalf("unknown-account delivery = %+v, want ignored", unknownDelivery)
		}
	})

	t.Run("tampered body is rejected and recorded", func(t *testing.T) {
		body := []byte("not-valid-encrypted-" + uuid.NewString())
		if status := postUnionBankWebhook(t, srv, body); status != http.StatusBadRequest {
			t.Fatalf("tampered webhook: want 400, got %d", status)
		}
		delivery := findWebhookDelivery(t, ctx, repository, unionBankWebhookProvider+":invalid:"+digest(body))
		if delivery.Provider != unionBankWebhookProvider || delivery.SignatureValid || delivery.ProcessingStatus != "rejected" {
			t.Fatalf("tampered delivery = %+v, want rejected invalid unionbank delivery", delivery)
		}
		if delivery.ErrorMessage != "decrypt failed" {
			t.Fatalf("tampered delivery error = %q, want decrypt failed", delivery.ErrorMessage)
		}
	})

	t.Run("interswitch webhook remains unaffected in unionbank mode", func(t *testing.T) {
		user := newUser("interswitch payer")
		if _, err := repository.EnsureStandingAccount(ctx, user.ID); err != nil {
			t.Fatal(err)
		}
		account := fmt.Sprintf("9330%06d", nextNumber()%1_000_000)
		if err := repository.MarkStandingAccountProvisioned(ctx, user.ID, account, "Xego Interswitch Payer", "Providus Bank", "interswitch", "ISW-"+uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		wallet, err := repository.EnsureUserWallet(ctx, user.ID, "Interswitch payer wallet")
		if err != nil {
			t.Fatal(err)
		}
		event := standingCreditEvent{
			UUID: uuid.NewString(), Event: "TRANSACTION.COMPLETED", Timestamp: time.Now().Unix(),
			Reference: "ISW-STD-" + uuid.NewString(), ResolverReference: account, Amount: 50_000,
		}
		if status := postStandingCredit(t, srv, event); status != http.StatusOK {
			t.Fatalf("interswitch standing credit: want 200, got %d", status)
		}
		if got, err := repository.WalletBalance(ctx, wallet.ID); err != nil || got != 50_000 {
			t.Fatalf("interswitch wallet balance=%d err=%v, want 50000", got, err)
		}
	})
}
