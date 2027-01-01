package app

import (
	"testing"

	"whatsapp-payment-demo/internal/config"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/service"
)

func TestBillProductsMergeMobileProductsAndHideKnownDuplicates(t *testing.T) {
	categories := []ports.BillCategory{
		{ID: 1, Name: "Utilities"},
		{ID: 3, Name: "Mobile Recharge"},
		{ID: 4, Name: "Airtime and Data"},
		{ID: 5, Name: "Internet Services"},
		{ID: 55, Name: "International Airtime"},
		{ID: 60, Name: "Pay TV"},
		{ID: 63, Name: "Airtel Data"},
		{ID: 68, Name: "Airtime Top-up"},
	}

	got := billProducts(categories)
	want := []string{"airtime", "data", "category:5", "category:1"}
	if len(got) != len(want) {
		t.Fatalf("billProducts() returned %d products, want %d: %+v", len(got), len(want), got)
	}
	for i, key := range want {
		if got[i].Key != key {
			t.Errorf("product %d key = %q, want %q", i, got[i].Key, key)
		}
	}
	if got[0].Label != "Airtime" || got[1].Label != "Mobile data" {
		t.Fatalf("mobile products should have familiar names: %+v", got[:2])
	}
	if ids := billCategoryIDsString(got[1].CategoryIDs); ids != "4,63" {
		t.Errorf("data category IDs = %q, want 4,63", ids)
	}
}

func TestBillValidityGroupsProviderNames(t *testing.T) {
	tests := []struct {
		name  string
		input string
		key   string
		label string
	}{
		{name: "daily with joined unit", input: "83MB valid for 1day (N100)", key: "daily", label: "Daily"},
		{name: "two days", input: "Daily Plan 200MB for 2 days", key: "two_days", label: "2 days"},
		{name: "weekly word", input: "1.5GB Weekly Plan", key: "weekly", label: "Weekly"},
		{name: "two week hyphen", input: "3GB 2-Week Plan", key: "two_weeks", label: "2 weeks"},
		{name: "monthly word", input: "75GB Monthly Plan", key: "monthly", label: "Monthly"},
		{name: "three months", input: "480GB 3-Month Plan", key: "three_months", label: "3 months"},
		{name: "HTML spaces", input: "5.2GB Anytime&#160;Data&#160;Plan Valid for 30 days", key: "monthly", label: "Monthly"},
		{name: "weekend", input: "Weekend_200 875MB", key: "weekend", label: "Weekend"},
		{name: "night only", input: "Night data bundle", key: "night", label: "Night only"},
		{name: "unstated", input: "One-off social bundle", key: "other", label: "Other / validity not stated"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			key, label := billValidity(test.input)
			if key != test.key || label != test.label {
				t.Errorf("billValidity(%q) = (%q, %q), want (%q, %q)", test.input, key, label, test.key, test.label)
			}
		})
	}
}

func TestBillItemPricePresentation(t *testing.T) {
	item := ports.BillItem{AmountKobo: 7491}
	if !billItemIsFixed("data", item) {
		t.Fatal("data bundle with a positive returned amount should be treated as fixed")
	}
	if billItemIsFixed("airtime", item) {
		t.Fatal("provider-variable airtime item should remain variable")
	}
	if got := roundBillPriceUpToNaira(item.AmountKobo); got != 7500 {
		t.Errorf("roundBillPriceUpToNaira(7491) = %d, want 7500", got)
	}
}

func TestQuicktellerLegacy9mobileBillersDisplayAsT2(t *testing.T) {
	for _, id := range []int{908, 205, 3961} {
		if got := billBillerLabel(ports.BillBiller{ID: id, Name: "9mobile"}); got != "T2 (9mobile)" {
			t.Errorf("billBillerLabel(ID=%d) = %q, want T2 (9mobile)", id, got)
		}
	}
	if got := billBillerLabel(ports.BillBiller{ID: 999, Name: "Airtel"}); got != "Airtel" {
		t.Errorf("unmapped biller label = %q, want Airtel", got)
	}
}

func TestTelegramReturnLinkTargetsConfiguredBotAppFirst(t *testing.T) {
	app := &App{cfg: config.Config{TelegramBotUsername: "@TricoxsysBot"}}
	link, label := app.channelReturnLink("telegram")
	if link != "https://t.me/TricoxsysBot" || label != "Telegram" {
		t.Fatalf("channelReturnLink(telegram) = (%q, %q)", link, label)
	}
	if got := app.channelReturnAppLink("telegram"); got != "tg://resolve?domain=TricoxsysBot" {
		t.Errorf("Telegram app link = %q", got)
	}
	if got := app.channelReturnFallback("telegram"); got != "https://t.me/TricoxsysBot" {
		t.Errorf("Telegram web fallback = %q", got)
	}
	if got := app.channelReturnFallback("whatsapp"); got != "" {
		t.Errorf("non-Telegram fallback = %q, want empty", got)
	}

	app.cfg.TelegramBotUsername = "https://t.me/OtherBot/"
	if link, _ := app.channelReturnLink("telegram"); link != "https://t.me/OtherBot" {
		t.Errorf("normalized Telegram web link = %q", link)
	}
	if got := app.channelReturnAppLink("telegram"); got != "tg://resolve?domain=OtherBot" {
		t.Errorf("normalized Telegram app link = %q", got)
	}
}

func TestBillFlowStepperMapsBackAndPaymentSteps(t *testing.T) {
	if wfOnePageFlows[service.WebFlowData] {
		t.Fatal("bill flow needs multiple steps and must not be treated as one-page")
	}
	for _, step := range []string{"", "product", "category", "biller", "validity", "item", "customer", "review", "checkout"} {
		if _, ok := wfFlowSteps(service.WebFlowData, step); !ok {
			t.Errorf("bill step %q has no stepper layout", step)
		}
	}
	planSteps, ok := wfFlowSteps(service.WebFlowData, "validity")
	if !ok || planSteps[2].State != "current" || planSteps[2].Label != "Plan" {
		t.Fatalf("validity should be represented by the Plan step, got %+v", planSteps)
	}
	if got := wfPaymentStepKey(service.WebFlowData); got != "review" {
		t.Errorf("bill payment step = %q, want review", got)
	}
}
