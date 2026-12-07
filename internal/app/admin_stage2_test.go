package app

import (
	"strings"
	"testing"
	"time"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/store"
)

func TestPaymentFilterNormalizes(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":           "all",
		"all":        "all",
		"succeeded":  "succeeded",
		"pending":    "pending",
		"failed":     "failed",
		"Failed":     "all",
		"bogus":      "all",
		" failed":    "all",
		"failed&x=1": "all",
	}
	for raw, want := range cases {
		if got := paymentFilter(raw); got != want {
			t.Errorf("paymentFilter(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestPaymentFilterTabsMarkActive(t *testing.T) {
	t.Parallel()
	tabs := paymentFilterTabs("failed")
	if len(tabs) != 4 {
		t.Fatalf("got %d filter tabs, want 4", len(tabs))
	}
	wantKeys := []string{"all", "succeeded", "pending", "failed"}
	wantLabels := []string{"All", "Succeeded", "Pending", "Unsuccessful"}
	for i, tab := range tabs {
		if tab.Key != wantKeys[i] || tab.Label != wantLabels[i] {
			t.Errorf("tab %d = %q/%q, want %q/%q", i, tab.Key, tab.Label, wantKeys[i], wantLabels[i])
		}
		if tab.Active != (tab.Key == "failed") {
			t.Errorf("tab %q active = %v, want %v", tab.Key, tab.Active, tab.Key == "failed")
		}
	}
	if tabs[0].URL != "/admin/payments" {
		t.Errorf("the all tab must not carry a query string, got %q", tabs[0].URL)
	}
	if tabs[3].URL != "/admin/payments?status=failed" {
		t.Errorf("failed tab URL = %q", tabs[3].URL)
	}
}

func TestPaymentFilterLabel(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"all":       "",
		"succeeded": "succeeded",
		"pending":   "pending",
		"failed":    "unsuccessful",
	}
	for filter, want := range cases {
		if got := paymentFilterLabel(filter); got != want {
			t.Errorf("paymentFilterLabel(%q) = %q, want %q", filter, got, want)
		}
	}
}

func TestAdminPaymentStatusAlwaysCarriesWordAndIcon(t *testing.T) {
	t.Parallel()
	for _, status := range []string{
		"succeeded", "failed", "abandoned", "expired",
		"draft", "awaiting_confirmation", "initialized", "pending", "refunded", "unknown",
	} {
		label, variant, icon := adminPaymentStatus(status)
		if label == "" {
			t.Errorf("status %q has no label; colour alone would carry the meaning", status)
		}
		if icon == "" {
			t.Errorf("status %q has no icon; colour alone would carry the meaning", status)
		}
		if status != "succeeded" && variant == "status-chip--ok" {
			t.Errorf("status %q is presented as a success", status)
		}
	}
	if label, variant, _ := adminPaymentStatus("succeeded"); label != "Succeeded" || variant != "status-chip--ok" {
		t.Errorf("succeeded = %q/%q", label, variant)
	}
	if label, _, _ := adminPaymentStatus("awaiting_confirmation"); label != "Awaiting confirmation" {
		t.Errorf("snake_case status was not humanized: %q", label)
	}
}

func TestAdminVerificationSeparatesConfirmedFromInbound(t *testing.T) {
	t.Parallel()
	label, variant, icon := adminVerification("whatsapp_confirmed")
	if variant != "status-chip--ok" || !strings.Contains(label, "confirmed") || icon == "" {
		t.Errorf("confirmed channel = %q/%q/%q", label, variant, icon)
	}
	// An inbound handle only proves a message arrived; it must not read as
	// verified.
	label, variant, _ = adminVerification("telegram_inbound")
	if variant != "" || !strings.Contains(label, "inbound") {
		t.Errorf("inbound handle must stay neutral, got %q/%q", label, variant)
	}
	label, variant, _ = adminVerification("unverified")
	if label != "Unverified" || variant != "" {
		t.Errorf("unverified = %q/%q", label, variant)
	}
	if label, _, _ := adminVerification(""); label != "Unverified" {
		t.Errorf("empty level = %q, want Unverified", label)
	}
}

func TestAdminUserRowsMarksOnboarding(t *testing.T) {
	t.Parallel()
	rows := adminUserRows([]store.User{
		{DisplayName: "Ada", VerificationLevel: "whatsapp_confirmed", OnboardingComplete: true},
		{DisplayName: "Bola", VerificationLevel: "whatsapp_inbound"},
	})
	if len(rows) != 2 {
		t.Fatalf("got %d rows", len(rows))
	}
	if rows[0].OnboardedLabel != "Complete" || rows[0].OnboardedVariant != "status-chip--ok" {
		t.Errorf("onboarded row = %q/%q", rows[0].OnboardedLabel, rows[0].OnboardedVariant)
	}
	if rows[1].OnboardedLabel != "Incomplete" || rows[1].OnboardedVariant == "" {
		t.Errorf("incomplete row = %q/%q", rows[1].OnboardedLabel, rows[1].OnboardedVariant)
	}
}

func stage2PaymentRows() []adminPaymentRow {
	created := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	return adminPaymentRows([]store.PaymentView{
		{
			Payment: domain.Payment{
				ProviderReference: "PSK-2026-0001",
				Provider:          "interswitch",
				AmountKobo:        250000,
				Status:            domain.StatusSucceeded,
				CreatedAt:         created,
			},
			UserName:     "Ada Obi",
			UserEmail:    "ada@example.com",
			MerchantName: "Mega Mart",
		},
		{
			Payment: domain.Payment{
				ProviderReference: "",
				AmountKobo:        125000,
				Status:            domain.StatusFailed,
				CreatedAt:         created,
			},
			UserName: "Bola Ade",
		},
	})
}

func TestPaymentsTemplateStage2(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName": "Faya", "Title": "Payments", "CSRF": "x",
		"AdminRole": "admin", "Path": "/admin/payments",
		"GeneratedAtLabel":   "30 Nov 2026 12:00 UTC",
		"PaymentFilter":      "failed",
		"PaymentFilterLabel": "unsuccessful",
		"PaymentFilters":     paymentFilterTabs("failed"),
		"Summary": store.Metrics{
			Payments: 20, Succeeded: 15, Failed: 2, Pending: 3,
			VolumeKobo: 250000, SuccessRate: 75,
		},
		"Payments": stage2PaymentRows(),
	}
	if err := tmpl.ExecuteTemplate(buf, "payments.html", data); err != nil {
		t.Fatalf("execute payments.html: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`data-admin-page-class="admin-main admin-page"`,
		`hx-history-elt`,
		`admin-kpi-band`,
		"All attempts",
		"Success rate",
		"Processed volume",
		`admin-table`,
		"Latest 100",
		"PSK-2026-0001",
		"Ada Obi",
		"Mega Mart",
		`status-chip status-chip--ok`,
		"Succeeded",
		"Not issued",
		"totals above cover all time",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("payments page missing %q", want)
		}
	}
	for _, rejected := range []string{`class="table-wrap"`, `class="status `, "Negotiation", "Deal Closed"} {
		if strings.Contains(out, rejected) {
			t.Errorf("payments page still renders legacy/CRM markup %q", rejected)
		}
	}
}

func TestPaymentsTemplateFilteredEmptyIsDistinctFromEmpty(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName": "Faya", "Title": "Payments", "CSRF": "x",
		"AdminRole": "admin", "Path": "/admin/payments",
		"PaymentFilter":      "failed",
		"PaymentFilterLabel": "unsuccessful",
		"PaymentFilters":     paymentFilterTabs("failed"),
		"Summary":            store.Metrics{},
		"Payments":           []adminPaymentRow{},
	}
	if err := tmpl.ExecuteTemplate(buf, "payments.html", data); err != nil {
		t.Fatalf("execute filtered-empty payments.html: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "No unsuccessful payments in the latest 100 attempts") {
		t.Error("filtered-empty state must name the active filter")
	}
	if !strings.Contains(out, `href="/admin/payments"`) {
		t.Error("filtered-empty state must offer a way back to all payments")
	}
	if strings.Contains(out, "No payments yet.") {
		t.Error("a filtered-empty list must not claim the platform has no payments")
	}
	if !strings.Contains(out, "No payments yet") {
		// The success-rate KPI has its own honest zero state.
		t.Error("zero-attempt KPI should say no payments yet instead of showing 0%")
	}
}

func TestPaymentsTemplateUnavailable(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName": "Faya", "Title": "Payments", "CSRF": "x",
		"AdminRole": "admin", "Path": "/admin/payments",
		"PaymentFilter": "all", "PaymentFilters": paymentFilterTabs("all"),
		"SummaryUnavailable":  true,
		"PaymentsUnavailable": true,
	}
	if err := tmpl.ExecuteTemplate(buf, "payments.html", data); err != nil {
		t.Fatalf("execute unavailable payments.html: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Some data is unavailable",
		"Payment attempts could not be loaded",
		"This is not an empty ledger",
		"Unavailable",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("unavailable payments page missing %q", want)
		}
	}
	if strings.Contains(out, "0.00") {
		t.Error("an unavailable summary must not be rendered as a zero amount")
	}
}

func TestUsersTemplateStage2(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName": "Faya", "Title": "Users", "CSRF": "x",
		"AdminRole": "admin", "Path": "/admin/users",
		"GeneratedAtLabel": "30 Nov 2026 12:00 UTC",
		"Summary":          store.UserSummary{Total: 120, Onboarded: 80, Confirmed: 64, Joined7d: 9},
		"Users": adminUserRows([]store.User{
			{
				DisplayName: "Ada Obi", AccountLevel: "individual",
				WhatsAppNumber: "+2348012345678", Email: "ada@example.com",
				VerificationLevel: "whatsapp_confirmed", OnboardingComplete: true,
				CreatedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
			},
			{DisplayName: "", VerificationLevel: "whatsapp_inbound"},
		}),
	}
	if err := tmpl.ExecuteTemplate(buf, "users.html", data); err != nil {
		t.Fatalf("execute users.html: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`data-admin-page-class="admin-main admin-page"`,
		`admin-kpi-band`,
		"Confirmed channel",
		"Joined (7d)",
		"Ada Obi",
		"Unnamed",
		"Whatsapp confirmed",
		"Whatsapp inbound",
		"Latest 100",
		"Handles are masked",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("users page missing %q", want)
		}
	}
	for _, rejected := range []string{`class="table-wrap"`, `class="status `, "Negotiation", "Add customer"} {
		if strings.Contains(out, rejected) {
			t.Errorf("users page still renders legacy/CRM markup %q", rejected)
		}
	}
}

func TestUsersTemplateEmptyAndUnavailable(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)

	empty := new(strings.Builder)
	if err := tmpl.ExecuteTemplate(empty, "users.html", map[string]any{
		"AppName": "Faya", "Title": "Users", "CSRF": "x",
		"AdminRole": "admin", "Path": "/admin/users",
		"Summary": store.UserSummary{},
		"Users":   []adminUserRow{},
	}); err != nil {
		t.Fatalf("execute empty users.html: %v", err)
	}
	if !strings.Contains(empty.String(), "No users yet.") {
		t.Error("empty directory state is missing")
	}

	unavailable := new(strings.Builder)
	if err := tmpl.ExecuteTemplate(unavailable, "users.html", map[string]any{
		"AppName": "Faya", "Title": "Users", "CSRF": "x",
		"AdminRole": "admin", "Path": "/admin/users",
		"SummaryUnavailable": true,
		"UsersUnavailable":   true,
	}); err != nil {
		t.Fatalf("execute unavailable users.html: %v", err)
	}
	out := unavailable.String()
	if !strings.Contains(out, "Customer accounts could not be loaded") || !strings.Contains(out, "This is not an empty directory") {
		t.Error("unavailable directory must not be presented as empty")
	}
}
