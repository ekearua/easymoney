package service

import (
	"context"
	"errors"
	"testing"

	"whatsapp-payment-demo/internal/ports"
)

type fixedPayoutReconciler struct {
	result ports.PayoutReconciliation
	err    error
}

func (r fixedPayoutReconciler) ReconcilePayout(context.Context, string) (ports.PayoutReconciliation, error) {
	return r.result, r.err
}

func TestReconcilePayoutResultRequiresMatchingAmountAndCurrency(t *testing.T) {
	request := ports.PayoutRequest{
		Reference:  "payout-1",
		AmountKobo: 12500,
		Currency:   "NGN",
	}
	tests := []struct {
		name   string
		status ports.PayoutReconciliation
		want   string
	}{
		{
			name: "verified NGN success",
			status: ports.PayoutReconciliation{
				Status: ports.PayoutReconcileSucceeded, AmountKobo: 12500, Currency: "NGN",
			},
			want: "succeeded",
		},
		{
			name: "verified numeric NGN success",
			status: ports.PayoutReconciliation{
				Status: ports.PayoutReconcileSucceeded, AmountKobo: 12500, Currency: "566",
			},
			want: "succeeded",
		},
		{
			name: "amount mismatch remains pending",
			status: ports.PayoutReconciliation{
				Status: ports.PayoutReconcileSucceeded, AmountKobo: 12499, Currency: "566",
			},
			want: "pending",
		},
		{
			name: "currency mismatch remains pending",
			status: ports.PayoutReconciliation{
				Status: ports.PayoutReconcileSucceeded, AmountKobo: 12500, Currency: "USD",
			},
			want: "pending",
		},
		{
			name:   "failed is final failure",
			status: ports.PayoutReconciliation{Status: ports.PayoutReconcileFailed},
			want:   "failed",
		},
		{
			name:   "pending remains pending",
			status: ports.PayoutReconciliation{Status: ports.PayoutReconcilePending},
			want:   "pending",
		},
		{
			name:   "unknown remains pending",
			status: ports.PayoutReconciliation{Status: ports.PayoutReconcileUnknown},
			want:   "pending",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := reconcilePayoutResult(context.Background(), fixedPayoutReconciler{result: test.status}, request)
			if err != nil {
				t.Fatalf("reconcile payout: %v", err)
			}
			if result.Status != test.want {
				t.Fatalf("status = %q, want %q", result.Status, test.want)
			}
		})
	}
}

func TestReconcilePayoutResultReturnsProviderError(t *testing.T) {
	wantErr := errors.New("provider unavailable")
	_, err := reconcilePayoutResult(context.Background(), fixedPayoutReconciler{err: wantErr}, ports.PayoutRequest{Reference: "payout-1"})
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}
