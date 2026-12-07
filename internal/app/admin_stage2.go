package app

import (
	"strings"

	"whatsapp-payment-demo/internal/store"
)

// adminFilterTab is one server-rendered link in a filter bar.
type adminFilterTab struct {
	Key    string
	Label  string
	URL    string
	Active bool
}

// paymentFilter normalizes a status query parameter. Anything unrecognized
// falls back to the unfiltered list rather than hiding every row.
func paymentFilter(raw string) string {
	switch raw {
	case "succeeded", "pending", "failed":
		return raw
	default:
		return "all"
	}
}

// paymentFilterLabel is the human label for a filter, used in empty states so
// the copy matches the tab the operator clicked.
func paymentFilterLabel(filter string) string {
	switch filter {
	case "succeeded":
		return "succeeded"
	case "pending":
		return "pending"
	case "failed":
		return "unsuccessful"
	default:
		return ""
	}
}

// paymentFilterTabs returns the status filters in display order.
func paymentFilterTabs(active string) []adminFilterTab {
	return []adminFilterTab{
		{Key: "all", Label: "All", URL: "/admin/payments", Active: active == "all"},
		{Key: "succeeded", Label: "Succeeded", URL: "/admin/payments?status=succeeded", Active: active == "succeeded"},
		{Key: "pending", Label: "Pending", URL: "/admin/payments?status=pending", Active: active == "pending"},
		{Key: "failed", Label: "Unsuccessful", URL: "/admin/payments?status=failed", Active: active == "failed"},
	}
}

// adminPaymentRow adds display-only status fields to a payment.
type adminPaymentRow struct {
	store.PaymentView
	StatusLabel   string
	StatusVariant string
	StatusIcon    string
}

// adminPaymentRows decorates payments for the table. A chip always carries a
// word and an icon, so colour is never the only signal.
func adminPaymentRows(payments []store.PaymentView) []adminPaymentRow {
	rows := make([]adminPaymentRow, 0, len(payments))
	for _, payment := range payments {
		label, variant, icon := adminPaymentStatus(string(payment.Status))
		rows = append(rows, adminPaymentRow{
			PaymentView:   payment,
			StatusLabel:   label,
			StatusVariant: variant,
			StatusIcon:    icon,
		})
	}
	return rows
}

// adminPaymentStatus maps a payment status to a human label, chip variant and
// redundant icon.
func adminPaymentStatus(status string) (label, variant, icon string) {
	switch status {
	case "succeeded":
		return "Succeeded", "status-chip--ok", "✓"
	case "failed", "abandoned":
		return titleStatus(status), "status-chip--failed", "×"
	case "expired":
		return "Expired", "status-chip--skipped", "–"
	case "draft", "awaiting_confirmation", "initialized", "pending":
		return titleStatus(status), "status-chip--warning", "•"
	default:
		return titleStatus(status), "", "–"
	}
}

// adminUserRow adds display-only verification and onboarding fields to a user.
type adminUserRow struct {
	store.User
	VerificationLabel   string
	VerificationVariant string
	VerificationIcon    string
	OnboardedLabel      string
	OnboardedVariant    string
	OnboardedIcon       string
}

// adminUserRows decorates users for the table.
func adminUserRows(users []store.User) []adminUserRow {
	rows := make([]adminUserRow, 0, len(users))
	for _, user := range users {
		verificationLabel, verificationVariant, verificationIcon := adminVerification(user.VerificationLevel)
		onboardedLabel, onboardedVariant, onboardedIcon := "Incomplete", "status-chip--warning", "•"
		if user.OnboardingComplete {
			onboardedLabel, onboardedVariant, onboardedIcon = "Complete", "status-chip--ok", "✓"
		}
		rows = append(rows, adminUserRow{
			User:                user,
			VerificationLabel:   verificationLabel,
			VerificationVariant: verificationVariant,
			VerificationIcon:    verificationIcon,
			OnboardedLabel:      onboardedLabel,
			OnboardedVariant:    onboardedVariant,
			OnboardedIcon:       onboardedIcon,
		})
	}
	return rows
}

// adminVerification distinguishes a confirmed channel from an inbound handle.
// An inbound handle proves a message arrived, not that the customer verified
// anything, so it stays neutral.
func adminVerification(level string) (label, variant, icon string) {
	level = strings.TrimSpace(level)
	switch {
	case level == "" || level == "unverified":
		return "Unverified", "", "–"
	case strings.HasSuffix(level, "_confirmed"):
		return titleStatus(strings.TrimSuffix(level, "_confirmed")) + " confirmed", "status-chip--ok", "✓"
	case strings.HasSuffix(level, "_inbound"):
		return titleStatus(strings.TrimSuffix(level, "_inbound")) + " inbound", "", "•"
	default:
		return titleStatus(level), "", "–"
	}
}

// titleStatus turns a snake_case status into a sentence-case label.
func titleStatus(value string) string {
	words := strings.ReplaceAll(value, "_", " ")
	if words == "" {
		return "Unknown"
	}
	return strings.ToUpper(words[:1]) + words[1:]
}
