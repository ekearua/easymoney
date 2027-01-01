package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"whatsapp-payment-demo/internal/domain"
)

func TestPostgresBillOrderTransitionUsesTypedParameters(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}

	ctx := context.Background()
	repository, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repository.Close)
	if err := repository.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	phone := fmt.Sprintf("+23480%010d", time.Now().UnixNano()%10_000_000_000)
	user, err := repository.GetOrCreateUser(ctx, phone)
	if err != nil {
		t.Fatal(err)
	}
	order, err := repository.CreateBillOrder(ctx, BillOrderView{
		UserID:       user.ID,
		Channel:      "whatsapp",
		Recipient:    phone,
		CategoryID:   1,
		CategoryName: "Test",
		BillerID:     1,
		BillerName:   "Test",
		ItemID:       "test-item",
		ItemName:     "Test item",
		PaymentCode:  "test-payment-code",
		CustomerID:   "123456",
		AmountKobo:   100,
		Currency:     "NGN",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = repository.pool.Exec(ctx, `DELETE FROM bill_orders WHERE id=$1`, order.ID)
		_, _ = repository.pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, user.ID)
	})

	tx, err := repository.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	status := domain.BillOrderDraft
	fulfilledAt := time.Date(2027, time.January, 1, 17, 0, 0, 0, time.UTC)
	for _, next := range []domain.BillOrderStatus{
		domain.BillOrderAwaitingPayment,
		domain.BillOrderPaid,
		domain.BillOrderFulfilling,
		domain.BillOrderFulfilled,
	} {
		var at *time.Time
		if next == domain.BillOrderFulfilled {
			at = &fulfilledAt
		}
		if _, err := repository.transitionBillOrderTx(ctx, tx, order.ID, status, next, "test.transition", map[string]any{}, at); err != nil {
			t.Fatalf("transition %s -> %s: %v", status, next, err)
		}
		status = next
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	updated, err := repository.BillOrderByID(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != domain.BillOrderFulfilled {
		t.Fatalf("status = %q, want %q", updated.Status, domain.BillOrderFulfilled)
	}
	if updated.FulfilledAt == nil {
		t.Fatal("fulfilled_at should be set for a fulfilled order")
	}
	if !updated.FulfilledAt.Equal(fulfilledAt) {
		t.Fatalf("fulfilled_at = %v, want %v", updated.FulfilledAt, fulfilledAt)
	}
}
