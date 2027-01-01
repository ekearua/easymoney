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
		AppName: "Faya", FlowType: "data", Step: "category", Token: "test-token",
		Title: "Airtime / Data / Bills", IsBillChooser: true,
		BillCategories: []webFlowOption{
			{Value: "1", Label: "Airtime", Kind: "airtime", Keywords: "airtime mtn airtel"},
			{Value: "2", Label: "Data", Kind: "data", Keywords: "data bundles mtn"},
			{Value: "3", Label: "Electricity", Kind: "electricity", Keywords: "electricity power"},
		},
		QuickBillCategories: []webFlowOption{
			{Value: "1", Label: "Airtime", Kind: "airtime", Keywords: "airtime mtn airtel"},
			{Value: "2", Label: "Data", Kind: "data", Keywords: "data bundles mtn"},
		},
		SavedBills: []webFlowSavedBill{{
			Action: "pay_saved_bill:abc", BillerName: "MTN", CustomerID: "08031234567",
			CategoryName: "Data", ItemName: "1GB", Kind: "data",
		}},
	}

	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "webflow.html", page); err != nil {
		t.Fatalf("execute webflow template: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"bill-chooser", "What do you want to pay for?", "Quick picks", "All categories",
		"Find a category", "Saved bills", "Pay again", "data-bill-search", "webflow-bills.js",
		`name="bill_category" value="3"`, `value="pay_saved_bill:abc"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered bill chooser missing %q", want)
		}
	}
}
