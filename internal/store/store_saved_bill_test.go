package store

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSavedBillsAreDeduplicatedAndListedNewestFirst(t *testing.T) {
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

	userID := uuid.New()
	if _, err := repository.pool.Exec(ctx, `INSERT INTO users (id, whatsapp_number) VALUES ($1,$2)`, userID, "testsaved"+userID.String()+"@example.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = repository.pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, userID)
	})

	first, err := repository.UpsertSavedBill(ctx, SavedBillView{
		UserID:        userID,
		CategoryID:    9,
		CategoryName:  "Electricity",
		BillerID:      91,
		BillerName:    "IE",
		ItemID:        "prepaid",
		ItemName:      "Prepaid",
		PaymentCode:   "IE-PRE",
		CustomerID:    "1234567890",
		CustomerName:  "Ada",
		CustomerField: "Meter",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := repository.UpsertSavedBill(ctx, SavedBillView{
		UserID:       userID,
		PaymentCode:  "IE-PRE",
		CustomerID:   " 1234567890 ",
		CustomerName: "Ada Obi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("repeated bill was not deduplicated: %s vs %s", first.ID, second.ID)
	}
	other, err := repository.UpsertSavedBill(ctx, SavedBillView{
		UserID:      userID,
		PaymentCode: "DSTV",
		CustomerID:  "1234567890",
	})
	if err != nil {
		t.Fatal(err)
	}

	bills, err := repository.ListSavedBills(ctx, userID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(bills) != 2 {
		t.Fatalf("expected 2 saved bills, got %d", len(bills))
	}
	if bills[0].ID != other.ID {
		t.Fatalf("expected newest bill first, got %s", bills[0].ID)
	}
	if bills[1].CustomerName != "Ada Obi" {
		t.Fatalf("expected upserted labels, got %q", bills[1].CustomerName)
	}

	found, err := repository.SavedBillByID(ctx, userID, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if found.PaymentCode != "IE-PRE" || found.CustomerID != "1234567890" {
		t.Fatalf("unexpected saved bill: %+v", found)
	}
	if _, err := repository.SavedBillByID(ctx, uuid.New(), first.ID); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected owner-scoped lookup to fail, got %v", err)
	}
}
