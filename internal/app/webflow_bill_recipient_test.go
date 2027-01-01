package app

import (
	"testing"

	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

func TestBillPaymentRecipientUsesTheValidatedCustomerNumber(t *testing.T) {
	flow := store.WebFlow{
		Channel: service.ChannelTelegram,
		Payload: map[string]string{
			"bill_customer_id": "08031234567",
		},
	}

	if got := billPaymentRecipient(flow); got != "08031234567" {
		t.Fatalf("billPaymentRecipient() = %q, want validated customer number", got)
	}
}
