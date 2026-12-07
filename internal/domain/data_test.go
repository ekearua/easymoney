package domain

import "testing"

func TestNormalizeNigerianPhone(t *testing.T) {
	tests := map[string]string{
		"08031234567":    "+2348031234567",
		"2348031234567":  "+2348031234567",
		"+2348031234567": "+2348031234567",
	}
	for input, want := range tests {
		got, err := NormalizeNigerianPhone(input)
		if err != nil {
			t.Fatalf("NormalizeNigerianPhone(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("NormalizeNigerianPhone(%q)=%q want %q", input, got, want)
		}
	}
	if _, err := NormalizeNigerianPhone("12345"); err == nil {
		t.Fatal("expected invalid phone to fail")
	}
}

func TestDataOrderTransitions(t *testing.T) {
	if !CanTransitionDataOrder(DataOrderAwaitingPayment, DataOrderPaid) {
		t.Fatal("awaiting_payment should transition to paid")
	}
	if CanTransitionDataOrder(DataOrderFulfilled, DataOrderFailed) {
		t.Fatal("fulfilled order must not transition to failed")
	}
}

func TestDataOrderReconciliationTransitions(t *testing.T) {
	t.Parallel()
	if !CanTransitionDataOrder(DataOrderFulfilling, DataOrderReconciliation) {
		t.Fatal("fulfilling order must be allowed to wait for provider reconciliation")
	}
	if !CanTransitionDataOrder(DataOrderReconciliation, DataOrderFulfilling) {
		t.Fatal("reconciliation-pending order must be claimable for a status query")
	}
	if CanTransitionDataOrder(DataOrderReconciliation, DataOrderPaid) {
		t.Fatal("a pending provider operation must not return to the submission-eligible paid state")
	}
	if !CanTransitionDataOrder(DataOrderReconciliation, DataOrderManualReview) {
		t.Fatal("an inconclusive provider operation must be able to enter manual review")
	}
	if CanTransitionDataOrder(DataOrderManualReview, DataOrderFulfilling) {
		t.Fatal("manual review must not automatically resubmit a provider operation")
	}
	if !CanTransitionDataOrder(DataOrderManualReview, DataOrderFulfilled) ||
		!CanTransitionDataOrder(DataOrderManualReview, DataOrderFailed) {
		t.Fatal("manual review must allow a later definitive provider outcome")
	}
}

func TestNewDataRequestCode(t *testing.T) {
	code, err := NewDataRequestCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != len("XG-DATA-12345678") {
		t.Fatalf("unexpected request code length: %q", code)
	}
	if code[:8] != "XG-DATA-" {
		t.Fatalf("unexpected request code prefix: %q", code)
	}
}
