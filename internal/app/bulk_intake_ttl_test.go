package app

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/store"
)

func TestIntakeLinkCustomTTL(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		input   string
		want    time.Duration
		wantOK  bool
		wantErr bool
	}{
		{name: "blank uses preset", input: "", wantOK: false},
		{name: "valid custom expiry", input: "2026-12-25T16:30", want: 30*time.Hour + 30*time.Minute, wantOK: true},
		{name: "maximum four weeks", input: "2027-01-21T10:00", want: 28 * 24 * time.Hour, wantOK: true},
		{name: "malformed value", input: "tomorrow", wantErr: true},
		{name: "past expiry", input: "2026-12-24T09:59", wantErr: true},
		{name: "current minute", input: "2026-12-24T10:00", wantErr: true},
		{name: "beyond four weeks", input: "2027-01-21T10:01", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := intakeLinkCustomTTL(tc.input, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr = %v", err, tc.wantErr)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if tc.wantOK && got != tc.want {
				t.Fatalf("ttl = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMerchantIntakeLinksTemplateRendersCustomExpiryPicker(t *testing.T) {
	link := store.BulkIntakeLink{
		ID: uuid.New(), Label: "Ward 3 campaign", TokenPrefix: "secret-prefix",
		Status: "active", MaxSubmissions: 1, ExpiresAt: time.Now().Add(time.Hour),
	}
	data := map[string]any{
		"Title": "Recipient intake links", "AppName": "Test", "CSRF": "csrf-token",
		"Role": "owner", "BulkEnabled": true, "Path": "/merchant/records/intake-links",
		"GeneratedAtLabel": "24 Dec 2026 10:00 UTC",
		"ExpiryMin":        "2026-12-24T10:01", "ExpiryMax": "2027-01-21T10:00",
		"ExpiryMinYear": 2026, "ExpiryMaxYear": 2027,
		"Links": []store.BulkIntakeLink{link}, "CreatedURL": "", "Revoked": false, "Error": "",
	}
	var output bytes.Buffer
	if err := bulkMerchantTemplates(t).ExecuteTemplate(&output, "merchant_intake_links.html", data); err != nil {
		t.Fatalf("render intake links page: %v", err)
	}
	body := output.String()
	for _, want := range []string{
		`type="datetime-local"`, `name="expires_at"`,
		`data-dp-min-year="2026"`, `data-dp-max-year="2027"`,
		`/static/date-picker.js`, "Link ID", link.ID.String(),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("intake links page missing %q", want)
		}
	}
	if strings.Contains(body, link.TokenPrefix) {
		t.Fatal("intake links page must not display the stored token prefix")
	}
}

func TestIntakePublicLinkPathUsesMerchantAndTitleSlugsAndLinkID(t *testing.T) {
	linkID := uuid.MustParse("4c60893f-928e-45c8-81fd-2f554ab423e7")
	got := intakePublicLinkPath("lagos-lunchbox", "Ward 3 campaign", linkID)
	want := "/r/lagos-lunchbox/ward-3-campaign/4c60893f-928e-45c8-81fd-2f554ab423e7"
	if got != want {
		t.Fatalf("intake URL path = %q, want %q", got, want)
	}
}
