package service

import (
	"context"
	"strings"

	"whatsapp-payment-demo/internal/ports"
)

// reconcilePayoutResult converts an authoritative rail lookup into a payout
// outcome. Unclear or mismatched results remain pending so callers never return
// funds while the transfer may have completed.
func reconcilePayoutResult(
	ctx context.Context,
	reconciler ports.PayoutReconciler,
	request ports.PayoutRequest,
) (ports.PayoutResult, error) {
	reconciliation, err := reconciler.ReconcilePayout(ctx, request.Reference)
	if err != nil {
		return ports.PayoutResult{}, err
	}

	result := ports.PayoutResult{
		ExternalRef: reconciliation.ExternalRef,
		Message:     reconciliation.Message,
	}
	switch reconciliation.Status {
	case ports.PayoutReconcileSucceeded:
		if reconciliation.AmountKobo != request.AmountKobo || !payoutCurrencyMatches(request.Currency, reconciliation.Currency) {
			result.Status = "pending"
			result.Message = "provider status did not match the requested amount and currency"
			return result, nil
		}
		result.Status = "succeeded"
	case ports.PayoutReconcileFailed:
		result.Status = "failed"
	case ports.PayoutReconcilePending, ports.PayoutReconcileUnknown:
		result.Status = "pending"
	default:
		result.Status = "pending"
		result.Message = "provider returned an unrecognized payout status"
	}
	return result, nil
}

func payoutCurrencyMatches(requested, reported string) bool {
	requested = strings.ToUpper(strings.TrimSpace(requested))
	reported = strings.ToUpper(strings.TrimSpace(reported))
	if requested == "NGN" {
		return reported == "NGN" || reported == "566"
	}
	return requested != "" && requested == reported
}
