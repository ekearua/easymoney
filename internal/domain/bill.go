package domain

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type BillOrderStatus string

const (
	BillOrderDraft           BillOrderStatus = "draft"
	BillOrderAwaitingPayment BillOrderStatus = "awaiting_payment"
	BillOrderPaid            BillOrderStatus = "paid"
	BillOrderFulfilling      BillOrderStatus = "fulfilling"
	BillOrderReconciliation  BillOrderStatus = "processing"
	BillOrderManualReview    BillOrderStatus = "reconciliation_required"
	BillOrderFulfilled       BillOrderStatus = "fulfilled"
	BillOrderFailed          BillOrderStatus = "failed"
	BillOrderExpired         BillOrderStatus = "expired"
	BillOrderCancelled       BillOrderStatus = "cancelled"
)

var billTransitions = map[BillOrderStatus]map[BillOrderStatus]bool{
	BillOrderDraft:           {BillOrderAwaitingPayment: true, BillOrderCancelled: true, BillOrderExpired: true},
	BillOrderAwaitingPayment: {BillOrderPaid: true, BillOrderCancelled: true, BillOrderExpired: true},
	BillOrderPaid:            {BillOrderFulfilling: true, BillOrderFailed: true},
	BillOrderFulfilling:      {BillOrderFulfilled: true, BillOrderFailed: true, BillOrderReconciliation: true, BillOrderManualReview: true},
	BillOrderReconciliation:  {BillOrderFulfilled: true, BillOrderFailed: true, BillOrderManualReview: true},
	BillOrderManualReview:    {BillOrderFulfilled: true, BillOrderFailed: true},
	BillOrderFailed:          {},
	BillOrderFulfilled:       {},
	BillOrderExpired:         {},
	BillOrderCancelled:       {},
}

func CanTransitionBillOrder(from, to BillOrderStatus) bool {
	allowed, ok := billTransitions[from]
	return ok && allowed[to]
}

func NormalizeBillRequestCode(input string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(input))
	if !billRequestCodePattern.MatchString(code) {
		return "", errors.New("invalid bill request code")
	}
	return code, nil
}

func NewBillRequestCode() (string, error) {
	var raw [5]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate bill request code: %w", err)
	}
	code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:])
	// XG-BILL-ABCD-EFGH
	return "XG-BILL-" + code[:4] + "-" + code[4:8], nil
}

func NormalizeBillProviderReference(reference string) (string, error) {
	reference = strings.TrimSpace(reference)
	switch len(reference) {
	case 12:
		for _, r := range reference {
			if r < '0' || r > '9' {
				return "", errors.New("provider reference must be 12 digits or 16 alphanumeric characters")
			}
		}
		return reference, nil
	case 16:
		refUpper := strings.ToUpper(reference)
		for _, r := range refUpper {
			if (r < '0' || r > '9') && (r < 'A' || r > 'Z') {
				return "", errors.New("provider reference must be 12 digits or 16 alphanumeric characters")
			}
		}
		return refUpper, nil
	default:
		return "", errors.New("provider reference must be 12 digits or 16 alphanumeric characters")
	}
}

var billRequestCodePattern = regexpMustCompile(`^XG-BILL-[A-Z2-7]{4}-[A-Z2-7]{4}$`)

func regexpMustCompile(pattern string) *regexp.Regexp { return regexp.MustCompile(pattern) }
