package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/store"
)

type tgConcatCmd struct {
	kind string
	args []string
	raw  string
}

func (s *ConversationService) tryHandleTelegramConcatenated(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) (bool, error) {
	if channel != ChannelTelegram {
		return false, nil
	}
	raw := strings.TrimSpace(input)
	if raw == "" || strings.HasPrefix(raw, "/") {
		return false, nil
	}
	lower := strings.ToLower(raw)
	if !(strings.Contains(raw, ",") || strings.Contains(raw, ";") || lower == "buy data" || lower == "my account" || lower == "my details" || lower == "merchant tools" || lower == "merchant" || lower == "merchants" || lower == "thrift" || lower == "thrift services") {
		return false, nil
	}
	cmds := splitTelegramCommands(raw)
	if len(cmds) == 0 {
		return false, nil
	}
	if len(cmds) == 1 && !strings.Contains(cmds[0].raw, ",") {
		switch strings.ToLower(strings.TrimSpace(cmds[0].raw)) {
		case "buy data":
			return true, s.handleMenu(ctx, channel, recipient, user, session, "buy data")
		case "my account", "my details":
			return true, s.handleMenu(ctx, channel, recipient, user, session, "my account")
		case "merchant tools", "merchant", "merchants":
			return true, s.handleMenu(ctx, channel, recipient, user, session, "merchant tools")
		case "thrift", "thrift services":
			return true, s.handleMenu(ctx, channel, recipient, user, session, "thrift")
		default:
			return false, nil
		}
	}

	handledAny := false
	var replies []string
	for _, cmd := range cmds {
		ok, msg, err := s.executeTelegramConcatenatedCommand(ctx, channel, recipient, user, session, cmd)
		if err != nil {
			return true, err
		}
		if ok {
			handledAny = true
			if strings.TrimSpace(msg) != "" {
				replies = append(replies, msg)
			}
			if loaded, err := s.store.LoadSession(ctx, user.ID); err == nil {
				session = loaded
			}
		}
	}
	if !handledAny {
		return false, nil
	}
	if len(replies) > 0 {
		return true, s.sendText(ctx, channel, recipient, strings.Join(replies, "\n\n"))
	}
	return true, nil
}

func splitTelegramCommands(input string) []tgConcatCmd {
	parts := strings.FieldsFunc(input, func(r rune) bool { return r == ';' || r == '\n' })
	var out []tgConcatCmd
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		fields := splitCSVish(p)
		if len(fields) == 0 {
			continue
		}
		out = append(out, tgConcatCmd{kind: strings.ToLower(strings.TrimSpace(fields[0])), args: fields[1:], raw: p})
	}
	if len(out) == 0 {
		fields := splitCSVish(strings.TrimSpace(input))
		if len(fields) > 0 {
			out = append(out, tgConcatCmd{kind: strings.ToLower(strings.TrimSpace(fields[0])), args: fields[1:], raw: strings.TrimSpace(input)})
		}
	}
	return out
}

func splitCSVish(s string) []string {
	raw := strings.Split(s, ",")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

func (s *ConversationService) executeTelegramConcatenatedCommand(ctx context.Context, channel, recipient string, user store.User, session store.Session, cmd tgConcatCmd) (bool, string, error) {
	switch cmd.kind {
	case "buy data", "data":
		intro := "Buy data (web page): pick network, plan, and phone number there."
		if len(cmd.args) > 0 {
			intro += "\nI got: " + strings.Join(cmd.args, ", ") + ". Open the page to confirm/select details."
		}
		if s.WebFlowEnabled(channel, WebFlowData) {
			_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowData, intro, "Open buy data", nil)
			return true, "", err
		}
		return true, "", s.sendText(ctx, channel, recipient, intro)
	case "my account", "account", "my details", "details":
		if err := s.handleMyDetails(ctx, channel, recipient, user, session); err != nil {
			return true, "", err
		}
		return true, "", nil
	case "merchant", "merchant tools", "merchants":
		if s.WebFlowEnabled(channel, WebFlowMerchantHub) {
			intro := "Merchant tools (web page):\n• Register business\n• Create invoice\n• Dashboard / KYB\n• Request upgrade\n\nTap the link to open. You can also send commands like: create invoice."
			_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowMerchantHub, intro, "Open merchant tools", nil)
			return true, "", err
		}
		return true, "", s.sendMerchantServicesMenu(ctx, channel, recipient)
	case "thrift":
		if s.WebFlowEnabled(channel, WebFlowThriftHub) {
			intro := "Thrift (web page):\n• Become individual\n• Create group\n• Join group\n• Pay contribution\n\nTap the link to open. You can also send: join thrift; create group."
			_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowThriftHub, intro, "Open thrift", nil)
			return true, "", err
		}
		return true, "", s.sendThriftMenu(ctx, channel, recipient)
	case "pay", "send", "transfer", "faya":
		return s.executeTelegramPayCommand(ctx, channel, recipient, user, session, cmd)
	default:
		return false, "", nil
	}
}

func (s *ConversationService) executeTelegramPayCommand(ctx context.Context, channel, recipient string, user store.User, session store.Session, cmd tgConcatCmd) (bool, string, error) {
	args := cmd.args
	if len(args) == 0 {
		if s.WebFlowEnabled(channel, WebFlowPay) {
			_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowPay, "Pay (web page): choose merchant and amount there.", "Open payments", nil)
			return true, "", err
		}
		return false, "", nil
	}
	if len(args) >= 3 && looksLikeAccountNumber(args[0]) {
		account := digitsOnly(args[0])
		name := ""
		bankCode := ""
		bankName := ""
		amountKobo := parseAmountArg(args[len(args)-1])
		middle := args[1 : len(args)-1]
		if len(middle) == 1 {
			name = middle[0]
		} else if len(middle) >= 2 {
			res, _, _ := resolveBankTokens(ctx, s.store, strings.Fields(strings.ToLower(middle[0])))
			if res.Code != "" {
				bankCode, bankName = res.Code, res.Name
				name = strings.Join(middle[1:], " ")
			} else {
				name = strings.Join(middle, " ")
			}
		}
		payload := map[string]string{"account_number": account}
		if name != "" {
			payload["account_name"] = name
			payload["recipient_name"] = name
		}
		if bankCode != "" {
			payload["bank_code"] = bankCode
			payload["bank_name"] = bankName
		}
		if amountKobo > 0 {
			payload["amount_kobo"] = strconv.FormatInt(amountKobo, 10)
		}
		summary := fmt.Sprintf("Command understood (send money):\n• Account: %s\n• Name: %s", account, valueOrDash(name))
		if bankName != "" {
			summary += "\n• Bank: " + bankName
		}
		if amountKobo > 0 {
			summary += "\n• Amount: " + domain.FormatNGN(amountKobo)
		} else {
			summary += "\n• Amount: (enter on page)"
		}
		summary += "\n\nI’ll open the secure web page to confirm and complete this. No money will be sent until you confirm there."
		if s.WebFlowEnabled(channel, WebFlowIndividualPay) {
			_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowIndividualPay, summary, "Open send money", payload)
			return true, "", err
		}
		return true, "", s.sendText(ctx, channel, recipient, summary+"\n\nWeb flow is not available on this channel right now.")
	}

	merchantName := args[0]
	amountKobo := int64(0)
	if len(args) >= 2 {
		amountKobo = parseAmountArg(args[len(args)-1])
		if len(args) > 2 {
			merchantName = strings.Join(args[:len(args)-1], " ")
		}
	}
	payload := map[string]string{"merchant_query": merchantName}
	merchants, _ := s.store.ListMerchants(ctx)
	if slug, ambiguous := merchantSlugFromText(merchantName, merchants); slug != "" && !ambiguous {
		payload["merchant_slug"] = slug
		if m, err := s.store.MerchantBySlug(ctx, slug); err == nil {
			merchantName = m.Name
		}
	}
	if amountKobo > 0 {
		payload["amount_kobo"] = strconv.FormatInt(amountKobo, 10)
	}
	summary := fmt.Sprintf("Command understood (pay merchant):\n• Merchant: %s", merchantName)
	if amountKobo > 0 {
		summary += "\n• Amount: " + domain.FormatNGN(amountKobo)
	} else {
		summary += "\n• Amount: (enter on page)"
	}
	summary += "\n\nI’ll open the secure web page to confirm and complete payment. No money will be sent until you confirm there."
	if s.WebFlowEnabled(channel, WebFlowPay) {
		_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowPay, summary, "Open payment page", payload)
		return true, "", err
	}
	return true, "", s.sendText(ctx, channel, recipient, summary)
}

func looksLikeAccountNumber(s string) bool { return len(digitsOnly(s)) == 10 }
func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func parseAmountArg(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.ReplaceAll(s, ",", "")
	s = strings.ReplaceAll(s, "ngn", "")
	s = strings.ReplaceAll(s, "₦", "")
	s = strings.ReplaceAll(s, "naira", "")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if k, err := domain.ParseNGNAmount(s, 0, 100000000000); err == nil {
		return k
	}
	d := digitsOnly(s)
	if d == "" {
		return 0
	}
	n, err := strconv.ParseInt(d, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n * 100
}
func valueOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
