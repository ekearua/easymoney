package service

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

type dataReconciliationProvider struct {
	submissions      int
	statusQueries    int
	validations      int
	planValidations  int
	lastReference    string
	statusQueryState string
}

func (p *dataReconciliationProvider) ValidateDataPlan(string, string, int64) error {
	p.planValidations++
	return nil
}

func (p *dataReconciliationProvider) ValidateDataCustomer(context.Context, string, string) error {
	p.validations++
	return nil
}

func (p *dataReconciliationProvider) FulfilData(_ context.Context, request ports.DataFulfilmentRequest) (ports.DataFulfilmentResult, error) {
	p.submissions++
	p.lastReference = request.ProviderReference
	return ports.DataFulfilmentResult{
		ProviderReference: request.ProviderReference,
		Status:            "pending",
	}, nil
}

func (p *dataReconciliationProvider) CheckDataStatus(_ context.Context, reference string) (ports.DataFulfilmentResult, error) {
	p.statusQueries++
	return ports.DataFulfilmentResult{
		ProviderReference: reference,
		Status:            p.statusQueryState,
	}, nil
}

// A pending Interswitch submission must only be reconciled by reference; the
// worker must never submit the paid order again after the initial POST.
func TestProcessFulfilmentsReconcilesPendingInterswitchRequestWithoutResubmitting(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	databaseURL := bulkServiceTestDBURL(t, base)
	ctx := context.Background()
	repository, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repository.Close)
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repository.Seed(ctx); err != nil {
		t.Fatal(err)
	}

	user, err := repository.GetOrCreateUser(ctx, "+2348000000099")
	if err != nil {
		t.Fatal(err)
	}
	merchant, err := repository.XegoDataMerchant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	provider := &dataReconciliationProvider{statusQueryState: "pending"}
	data := NewDataService(repository, nil, provider)
	data.SetProviderName("interswitch")
	data.SetInterswitchReferencePrefix("1453")
	order, err := data.CreateOrder(ctx, user, ChannelTelegram, user.WhatsAppNumber, "MTN1GB", "+2348031234567")
	if err != nil {
		t.Fatal(err)
	}
	receiptToken, err := domain.NewReceiptToken()
	if err != nil {
		t.Fatal(err)
	}
	checkoutToken, err := domain.NewCheckoutToken()
	if err != nil {
		t.Fatal(err)
	}
	paymentID := uuid.New()
	if _, err := repository.CreatePayment(ctx, domain.Payment{
		ID: paymentID, UserID: user.ID, MerchantID: merchant.ID,
		AmountKobo: order.AmountKobo, Currency: "NGN", Status: domain.StatusDraft,
		Provider: "interswitch", ProviderReference: domain.NewProviderReference(),
		Channel: ChannelTelegram, Recipient: user.WhatsAppNumber,
		ReceiptToken: receiptToken, CheckoutToken: checkoutToken, Metadata: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.AttachDataOrderPayment(ctx, order.ID, paymentID); err != nil {
		t.Fatal(err)
	}
	for _, status := range []domain.PaymentStatus{domain.StatusAwaitingConfirmation, domain.StatusInitialized, domain.StatusSucceeded} {
		if _, err := repository.TransitionPayment(ctx, paymentID, status, "test", nil); err != nil {
			t.Fatal(err)
		}
	}

	if err := data.ProcessFulfilments(ctx, 10); err != nil {
		t.Fatalf("initial fulfilment: %v", err)
	}
	if provider.planValidations != 2 || provider.validations != 1 || provider.submissions != 1 || provider.statusQueries != 0 {
		t.Fatalf("unexpected first-attempt counts: plan_validation=%d validation=%d submit=%d query=%d", provider.planValidations, provider.validations, provider.submissions, provider.statusQueries)
	}
	if len(provider.lastReference) != 12 || provider.lastReference[:4] != "1453" {
		t.Fatalf("provider reference = %q, want 1453 plus eight digits", provider.lastReference)
	}

	updated, err := repository.DataOrderByID(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != domain.DataOrderReconciliation || updated.ProviderReference != provider.lastReference {
		t.Fatalf("expected persisted reconciliation state/reference, got status=%q reference=%q", updated.Status, updated.ProviderReference)
	}

	if err := data.ProcessFulfilments(ctx, 10); err != nil {
		t.Fatalf("not-yet-due reconciliation pass: %v", err)
	}
	if provider.submissions != 1 || provider.statusQueries != 0 {
		t.Fatalf("not-yet-due order was reprocessed: submit=%d query=%d", provider.submissions, provider.statusQueries)
	}
	for check := 0; check < 11; check++ {
		statement := `UPDATE data_orders SET provider_next_check_at=now()-interval '1 second' WHERE id='` + order.ID.String() + `'`
		if _, err := repository.RawExec(ctx, statement); err != nil {
			t.Fatal(err)
		}
		err := data.ProcessFulfilments(ctx, 10)
		if check < 10 && err != nil {
			t.Fatalf("status reconciliation %d: %v", check+1, err)
		}
		if check == 10 && err == nil {
			t.Fatal("expected the max inconclusive threshold to signal manual review")
		}
	}
	updated, err = repository.DataOrderByID(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != domain.DataOrderManualReview {
		t.Fatalf("after max inconclusive checks, status = %q, want %q", updated.Status, domain.DataOrderManualReview)
	}
	if provider.submissions != 1 || provider.statusQueries != 11 {
		t.Fatalf("reconciliation resubmitted order: submit=%d query=%d", provider.submissions, provider.statusQueries)
	}
	if err := data.ProcessFulfilments(ctx, 10); err != nil {
		t.Fatalf("manual-review order should not be polled automatically: %v", err)
	}
	if provider.submissions != 1 || provider.statusQueries != 11 {
		t.Fatalf("manual-review order was automatically retried: submit=%d query=%d", provider.submissions, provider.statusQueries)
	}
}
