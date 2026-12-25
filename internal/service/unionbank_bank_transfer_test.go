package service

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

type scriptedDVAGateway struct {
	store *store.Store

	initializeCalls int
	verifyCalls     int
	transferCalls   int
	dynamicCalls    int
	transferInput   ports.InitializePayment
	dynamicRefs     []string
}

func (g *scriptedDVAGateway) Initialize(context.Context, ports.InitializePayment) (ports.Checkout, error) {
	g.initializeCalls++
	return ports.Checkout{}, errors.New("card Initialize must not be called for a bank-transfer DVA")
}

func (g *scriptedDVAGateway) Verify(context.Context, string, int64) (ports.Verification, error) {
	g.verifyCalls++
	return ports.Verification{}, errors.New("card Verify must not be called for a bank-transfer DVA")
}

func (g *scriptedDVAGateway) ValidateWebhook([]byte, string) (ports.GatewayWebhook, error) {
	return ports.GatewayWebhook{}, errors.New("card ValidateWebhook must not be called")
}

func (g *scriptedDVAGateway) Transfer(_ context.Context, input ports.InitializePayment) (ports.TransferInstruction, error) {
	g.transferCalls++
	g.transferInput = input
	return ports.TransferInstruction{
		AccountNumber: "2229775116",
		AccountName:   "XEGO LAGOS-LUNCHBOX",
		BankName:      "Union Bank",
		Reference:     "LINK-UB-1",
		ValidityMins:  60,
		ExpiresAt:     time.Now().Add(time.Hour),
	}, nil
}

func (g *scriptedDVAGateway) VerifyDynamicTransfer(_ context.Context, reference string, amountKobo int64) (ports.Verification, error) {
	g.dynamicCalls++
	g.dynamicRefs = append(g.dynamicRefs, reference)
	return ports.Verification{
		Reference:  reference,
		Status:     "success",
		AmountKobo: amountKobo,
		Currency:   "NGN",
		Domain:     "unionbank",
		Channel:    "bank_transfer",
	}, nil
}

// TestUnionBankBankTransferRouting proves BANK_TRANSFER_MODE=unionbank routes
// dynamic-virtual-account initialization to Transfer and settlement/reconciliation
// requeries to VerifyDynamicTransfer rather than the card gateway methods.
func TestUnionBankBankTransferRouting(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	databaseURL := serviceTestDBURL(t, base)
	repository, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repository.Close() })
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	truncateServiceData(t, ctx, databaseURL)
	if err := repository.Seed(ctx); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		BaseURL:                "https://demo.xego.ng",
		SessionTTL:             30 * time.Minute,
		PaymentMinKobo:         1_000,
		PaymentMaxKobo:         10_000_000,
		FeeDVABPS:              150,
		FeeDVAFixedKobo:        0,
		FeeDVACapKobo:          150_000,
		BankTransferMode:       "unionbank",
		WhatsAppTemplateName:   "payment_status_update",
		WhatsAppTemplateLocale: "en",
	}
	logger := testLogger()
	gateway := &scriptedDVAGateway{store: repository}
	gateways := map[string]ports.PaymentGateway{ProviderBankTransfer: gateway}
	payments := NewPaymentService(cfg, repository, gateways, NewProviderRouter(gateways, logger), logger)

	payer, err := repository.GetOrCreateUser(ctx, "+2348012340777")
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ConfirmUserNumber(ctx, payer.ID); err != nil {
		t.Fatal(err)
	}
	merchant, err := repository.MerchantBySlug(ctx, "lagos-lunchbox")
	if err != nil {
		t.Fatal(err)
	}

	payment, err := payments.CreateCollectionDraft(ctx, payer, merchant, 5_000, ProviderBankTransfer, ChannelWhatsApp, payer.WhatsAppNumber)
	if err != nil {
		t.Fatal(err)
	}
	if payment.Provider != ProviderBankTransfer || payment.Status != domain.StatusAwaitingConfirmation {
		t.Fatalf("unexpected draft: provider=%q status=%q", payment.Provider, payment.Status)
	}
	payment, err = payments.InitializeCheckout(ctx, payment)
	if err != nil {
		t.Fatalf("InitializeCheckout: %v", err)
	}
	if payment.Status != domain.StatusInitialized {
		t.Fatalf("status after initialize = %q, want initialized", payment.Status)
	}
	if gateway.initializeCalls != 0 || gateway.verifyCalls != 0 {
		t.Fatalf("card methods were called: initialize=%d verify=%d", gateway.initializeCalls, gateway.verifyCalls)
	}
	if gateway.transferCalls != 1 {
		t.Fatalf("Transfer calls = %d, want 1", gateway.transferCalls)
	}
	if gateway.transferInput.Reference != payment.ProviderReference || gateway.transferInput.AmountKobo != payment.AmountKobo {
		t.Fatalf("Transfer input = %+v, payment ref=%q amount=%d", gateway.transferInput, payment.ProviderReference, payment.AmountKobo)
	}
	instruction, err := repository.VirtualAccountInstructionByPaymentID(ctx, payment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if instruction.Provider != "unionbank" || instruction.AccountNumber != "2229775116" ||
		instruction.ProviderReference != "LINK-UB-1" || instruction.BankName != "Union Bank" {
		t.Fatalf("persisted instruction = %+v", instruction)
	}

	// The webhook path and worker reconciliation both converge on
	// VerifyAndApply, which must use VerifyDynamicTransfer, not card Verify.
	updated, changed, err := payments.VerifyAndApply(ctx, payment.ProviderReference, "unionbank.webhook")
	if err != nil {
		t.Fatalf("VerifyAndApply: %v", err)
	}
	if !changed || updated.Status != domain.StatusSucceeded {
		t.Fatalf("first verification: changed=%v status=%q", changed, updated.Status)
	}
	if gateway.dynamicCalls != 1 || gateway.verifyCalls != 0 || len(gateway.dynamicRefs) != 1 || gateway.dynamicRefs[0] != payment.ProviderReference {
		t.Fatalf("dynamic verification calls=%d refs=%v card verify=%d", gateway.dynamicCalls, gateway.dynamicRefs, gateway.verifyCalls)
	}

	// Replaying the requery (e.g. worker reconciliation after webhook) is
	// idempotent: same requery path, no second state change.
	replayed, changedAgain, err := payments.VerifyAndApply(ctx, payment.ProviderReference, "reconcile")
	if err != nil {
		t.Fatalf("replayed VerifyAndApply: %v", err)
	}
	if changedAgain || replayed.Status != domain.StatusSucceeded {
		t.Fatalf("replay: changed=%v status=%q", changedAgain, replayed.Status)
	}
	if gateway.dynamicCalls != 2 || gateway.verifyCalls != 0 {
		t.Fatalf("after replay dynamic=%d cardVerify=%d", gateway.dynamicCalls, gateway.verifyCalls)
	}
}
