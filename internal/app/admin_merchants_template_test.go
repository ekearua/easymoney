package app

import (
	"bytes"
	"strings"
	"testing"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/store"
)

func TestMerchantAdminTemplateShowsAndUpdatesOwnerEmail(t *testing.T) {
	merchant := store.Merchant{ID: uuid.New(), Name: "Trippy"}
	data := map[string]any{
		"Title": "Merchants", "AppName": "Test", "AdminRole": "admin", "CSRF": "csrf-token",
		"Merchants": []store.Merchant{merchant}, "Registrations": []store.MerchantRegistration{},
		"OwnerEmails": map[uuid.UUID]string{merchant.ID: "owner@example.com"},
		"BulkEnabled": map[uuid.UUID]bool{}, "BulkWalletBalance": map[uuid.UUID]int64{},
		"BulkTotalSpent": map[uuid.UUID]int64{}, "BulkCompletedBatches": map[uuid.UUID]int{},
		"BulkTotalBatches": map[uuid.UUID]int{}, "BulkRecipientsPaid": map[uuid.UUID]int{},
		"Members":  map[uuid.UUID][]store.MerchantMember{},
		"Settings": map[uuid.UUID]store.MerchantBulkSettings{},
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchants.html", data); err != nil {
		t.Fatalf("render merchant management page: %v", err)
	}
	body := output.String()
	for _, want := range []string{
		"Current owner email: owner@example.com",
		"/admin/merchants/" + merchant.ID.String() + "/owner-email",
		`name="owner_email" value="owner@example.com"`,
		`name="csrf_token" value="csrf-token"`,
		"Update owner email",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("merchant management page missing %q", want)
		}
	}
}
