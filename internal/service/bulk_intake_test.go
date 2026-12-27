package service

import (
	"testing"

	"whatsapp-payment-demo/internal/store"
)

func TestValidateIntakeSubmissionAllowsUngroupedImports(t *testing.T) {
	in := store.BulkIntakeSubmissionInput{
		PhoneE164: "+2348012345678", DisplayName: "Ada Example",
		BVN: "12345678901", NIN: "10987654321", VIN: "ABCDEFGH12345",
		AccountNumber: "0123456789", BankName: "Example Bank", AccountName: "Ada Example",
		State: "Lagos", LGA: "Ikeja", Ward: "Ward 1", PollingUnit: "Unit 1",
	}
	if got := ValidateIntakeSubmission(in); !got.Valid() {
		t.Fatalf("an ungrouped import row failed validation: %+v", got.FieldErrors)
	}
}

func TestNormalizeIntakeVINRemovesGroupingSpaces(t *testing.T) {
	if got, want := NormalizeIntakeVIN("abcd efgh 1234 56789"), "ABCDEFGH123456789"; got != want {
		t.Fatalf("normalized VIN = %q, want %q", got, want)
	}
}
