package app

import (
	"html/template"
	"strings"
	"testing"

	"whatsapp-payment-demo/web"
)

func TestWebflowBillChooserRendersRedesignedPage(t *testing.T) {
	tmpl, err := template.New("").ParseFS(web.Assets, "templates/webflow.html")
	if err != nil {
		t.Fatalf("parse webflow template: %v", err)
	}
	page := webFlowPage{
		AppName: "Faya", FlowType: "data", Step: "product", Token: "test-token",
		Title: "Airtime, data and bills", IsBillChooser: true,
		BillChooserTitle:  "Airtime, data and bills",
		BillChooserPrompt: "Choose what you want to pay for.",
		BillChoiceField:   "bill_category",
		WhatsAppLink:      "https://t.me/TricoxsysBot",
		ReturnAppURL:      "tg://resolve?domain=TricoxsysBot",
		ReturnFallbackURL: "https://t.me/TricoxsysBot",
		BillCategories: []webFlowOption{
			{Value: "1", Label: "Airtime", Kind: "airtime", Keywords: "airtime mtn airtel"},
			{Value: "2", Label: "Data", Kind: "data", Keywords: "data bundles mtn"},
			{Value: "3", Label: "Electricity", Kind: "electricity", Keywords: "electricity power"},
		},
		SavedBills: []webFlowSavedBill{{
			Action: "pay_saved_bill:abc", BillerName: "MTN", CustomerID: "0803•••4567",
			CategoryName: "Data", ItemName: "1GB", Kind: "data",
		}},
	}

	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "webflow.html", page); err != nil {
		t.Fatalf("execute webflow template: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"bill-chooser", "Choose what you want to pay for.", "Products",
		"Search products", "Saved bills", "Pay again", "data-bill-search", "webflow-bills.js",
		`name="bill_category" value="3"`, `value="pay_saved_bill:abc"`,
		`href="https://t.me/TricoxsysBot" data-return-app-link data-app-link="tg://resolve?domain=TricoxsysBot" data-web-fallback="https://t.me/TricoxsysBot"`,
		`<form id="wf-bill-chooser" class="bill-page" method="post" action="/w/test-token">`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered bill chooser missing %q", want)
		}
	}
	if strings.Contains(out, "Quick picks") {
		t.Fatal("product chooser must not duplicate products in a separate quick-picks section")
	}
	if strings.Contains(out, "08031234567") {
		t.Fatal("saved-bill chooser must not render an unmasked customer ID")
	}
	formStart := strings.Index(out, `<form id="wf-bill-chooser"`)
	if formStart < 0 {
		t.Fatal("chooser POST form was not rendered")
	}
	formEnd := strings.Index(out[formStart:], "</form>")
	for _, control := range []string{`name="bill_category" value="3"`, `value="pay_saved_bill:abc"`} {
		controlIndex := strings.Index(out, control)
		if formEnd < 0 || controlIndex < formStart || controlIndex >= formStart+formEnd {
			t.Errorf("chooser control %q is outside the chooser POST form", control)
		}
	}
}

func TestMaskSavedBillCustomerID(t *testing.T) {
	tests := []struct {
		name       string
		customerID string
		want       string
	}{
		{name: "phone number", customerID: "08031234567", want: "0803•••4567"},
		{name: "short identifier", customerID: "12345678", want: "••••5678"},
		{name: "very short identifier", customerID: "1234", want: "••34"},
		{name: "trims surrounding space", customerID: "  123456789  ", want: "1234•6789"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maskSavedBillCustomerID(tt.customerID); got != tt.want {
				t.Errorf("maskSavedBillCustomerID(%q) = %q, want %q", tt.customerID, got, tt.want)
			}
		})
	}
}
