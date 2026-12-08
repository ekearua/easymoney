package service

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

func (s *ConversationService) handleSessionSwitchConfirm(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "switch_yes", "yes", "switch", "confirm":
		pendingType := session.Data["pending_type"]
		pendingCommand := session.Data["pending_command"]
		prevState := session.Data["prev_state"]
		prevDataRaw := session.Data["prev_data"]
		var prevData map[string]string
		if prevDataRaw != "" {
			_ = json.Unmarshal([]byte(prevDataRaw), &prevData)
		}
		if prevState != "" {
			oldSession := store.Session{UserID: user.ID, State: prevState, Data: prevData}
			s.abandonSessionPayment(ctx, user, oldSession)
		}
		// "Back to main menu" means cancel the active session outright.
		if pendingType == "menu" {
			session.State, session.Data = "menu", map[string]string{}
			if err := s.saveSession(ctx, session); err != nil {
				return err
			}
			return s.sendMenu(ctx, channel, recipient, user)
		}
		// Route the chosen service through handleMenu, the single source of
		// truth for both free-text commands and interactive row selections.
		if strings.TrimSpace(pendingCommand) != "" {
			session.State, session.Data = "menu", map[string]string{}
			if err := s.saveSession(ctx, session); err != nil {
				return err
			}
			return s.handleMenu(ctx, channel, recipient, user, session, pendingCommand)
		}
		return s.resetWithMessage(ctx, channel, recipient, user, session, "That session expired. Please start again.")
	case "switch_no", "no", "continue", "stay":
		prevState := session.Data["prev_state"]
		prevDataRaw := session.Data["prev_data"]
		if prevState == "" {
			return s.resetWithMessage(ctx, channel, recipient, user, session, "That session expired. Please start again.")
		}
		var prevData map[string]string
		if prevDataRaw != "" {
			_ = json.Unmarshal([]byte(prevDataRaw), &prevData)
		}
		session.State = prevState
		session.Data = prevData
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.redispatchToState(ctx, channel, recipient, user, session)
	default:
		return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
			To:   recipient,
			Body: "Switch tasks or stay with what you're doing?",
			Buttons: []ports.InteractiveButton{
				{ID: "switch_yes", Title: "Switch"},
				{ID: "switch_no", Title: "Stay"},
			},
		})
	}
}

func (s *ConversationService) handleConfirmation(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	if input != "confirm_payment" && !strings.EqualFold(input, "confirm") && !strings.EqualFold(input, "continue") {
		return s.sendText(ctx, channel, recipient, "Choose Continue or Cancel to proceed.")
	}
	payment, err := s.paymentFromSession(ctx, user, session)
	if err != nil {
		return s.resetWithMessage(ctx, channel, recipient, user, session, "That payment session expired. Please start again.")
	}
	// W1: wallet-funded payments are confirmed inline — the wallet is debited
	// and the payment succeeds immediately, with no hosted checkout. On a
	// failure the session is kept so the customer can retry or choose another
	// method from the menu. In Interswitch wallet mode, the debit requires a
	// one-time PIN entered in a secure browser flow, never in chat.
	if payment.Provider == ProviderWallet {
		if s.cfg.InterswitchWalletsEnabled {
			link, err := s.ensureWalletPaymentPINWebFlow(ctx, channel, recipient, user, session, payment)
			if err != nil {
				return s.sendText(ctx, channel, recipient, "Your wallet payment needs to be confirmed in a secure browser page, but that page could not be opened right now. Please try again from the payment flow.")
			}
			return s.sendCheckout(ctx, channel, recipient, "Confirm your wallet payment securely.\n\nEnter your 4-digit wallet PIN on the secure page to complete this payment. Your PIN is never asked for in chat.", link)
		}
		_, changed, err := s.payments.ConfirmWalletPayment(ctx, payment)
		if err != nil {
			if errors.Is(err, store.ErrInsufficientWalletBalance) {
				return s.sendText(ctx, channel, recipient,
					fmt.Sprintf("Your wallet balance is too low for this payment (%s).\n\nTop up your wallet, then tap Continue to try again - or type MENU to choose another payment method.", domain.FormatNGN(payment.AmountKobo)))
			}
			if errors.Is(err, store.ErrProgramNotActive) {
				return s.sendText(ctx, channel, recipient,
					"This programme has been paused by the sponsor, so its funds can't be spent right now. Nothing was taken.\n\nType MENU to pay another way.")
			}
			if errors.Is(err, store.ErrPurseMerchantNotApproved) {
				return s.sendText(ctx, channel, recipient,
					"This merchant is no longer approved to accept the programme funding that would have paid for this, so the payment was stopped and nothing was taken.\n\nType MENU to choose another way to pay.")
			}
			if errors.Is(err, store.ErrPurseExpired) || errors.Is(err, store.ErrPurseNotActive) {
				return s.sendText(ctx, channel, recipient,
					"Those programme funds have expired and went back to the sponsor, so this purchase can't be paid from them. Nothing was taken.\n\nType MENU to pay another way.")
			}
			if errors.Is(err, store.ErrWalletNotActive) {
				return s.sendText(ctx, channel, recipient,
					"Wallet payments need an active wallet. Confirm your account to reach level L1 and activate your wallet - or type MENU to choose another payment method.")
			}
			slog.Error("wallet payment confirmation failed", "payment_id", payment.ID, "error", err)
			return s.sendText(ctx, channel, recipient, "The wallet payment couldn't be completed. Tap Continue to retry, or type MENU to return to the menu.")
		}
		session.State, session.Data = "menu", map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		_ = changed
		if payment.PurseID != nil && payment.PurseAmountKobo >= payment.AmountKobo {
			return s.sendText(ctx, channel, recipient,
				fmt.Sprintf("✅ Paid from your programme funds.\n\nMerchant: %s\nAmount: %s\n\nThis came from restricted programme funding, so it stayed inside the programme.\n\nReceipt: %s/receipts/%s",
					payment.MerchantName, domain.FormatNGN(payment.AmountKobo), s.cfg.BaseURL, payment.ReceiptToken))
		}
		if payment.PurseID != nil {
			return s.sendText(ctx, channel, recipient,
				fmt.Sprintf("✅ Payment complete.\n\nMerchant: %s\nTotal: %s\n\n%s came from your restricted programme funds and %s from your wallet.\n\nReceipt: %s/receipts/%s",
					payment.MerchantName, domain.FormatNGN(payment.AmountKobo),
					domain.FormatNGN(payment.PurseAmountKobo), domain.FormatNGN(payment.AmountKobo-payment.PurseAmountKobo),
					s.cfg.BaseURL, payment.ReceiptToken))
		}
		return s.sendText(ctx, channel, recipient,
			fmt.Sprintf("✅ Paid from your Xego wallet.\n\nMerchant: %s\nAmount: %s\n\nReceipt: %s/receipts/%s",
				payment.MerchantName, domain.FormatNGN(payment.AmountKobo), s.cfg.BaseURL, payment.ReceiptToken))
	}
	// Non-wallet rails route straight to the secure payment page: the
	// gateway (Interswitch hosted fields for cards, DVA instructions for
	// transfers) is initialized right now so the button opens the real
	// gateway, not an extra intermediate review hop. The review was already
	// shown before the customer tapped Continue.
	session.State, session.Data = "menu", map[string]string{}
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	return s.sendPaymentCheckoutLink(ctx, channel, recipient, payment)
}

// sendPaymentCheckoutLink initializes the gateway for a drafted payment and
// sends the chat message whose button opens the real payment page: the
// Interswitch hosted-fields page for cards, or the DVA transfer instructions
// for bank transfers. On an initialize failure it falls back to the hosted
// review page, which offers the retry affordance.
func (s *ConversationService) sendPaymentCheckoutLink(ctx context.Context, channel, recipient string, payment store.PaymentView) error {
	body := fmt.Sprintf("Your secure checkout is ready.\n\nMerchant: %s\nAmount: %s\n\nXego will verify the result before issuing your receipt.", payment.MerchantName, domain.FormatNGN(payment.AmountKobo))
	updated, err := s.payments.InitializeCheckout(ctx, payment)
	if err != nil {
		slog.Warn("checkout initialize for chat payment failed", "payment_id", payment.ID, "provider", payment.Provider, "error", err)
		return s.sendCheckout(ctx, channel, recipient, body, s.payments.HostedCheckoutURL(payment))
	}
	return s.sendCheckout(ctx, channel, recipient, body, updated.CheckoutURL)
}

func (s *ConversationService) sendAccountConfirmation(ctx context.Context, channel, recipient string) error {
	label := "WhatsApp number"
	switch channel {
	case ChannelTelegram:
		label = "Telegram account"
	case ChannelInstagram:
		label = "Instagram account"
	case ChannelFacebookMessenger:
		label = "Facebook Messenger account"
	case ChannelTikTok:
		label = "TikTok account"
	}
	return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
		To:   recipient,
		Body: fmt.Sprintf("Xego will use this %s as your account identity.\n\nConfirm this account?", label),
		Buttons: []ports.InteractiveButton{
			{ID: "confirm_account", Title: "Confirm"},
			{ID: "change_email", Title: "Change email"},
			{ID: "cancel_account", Title: "Cancel"},
		},
	})
}

func (s *ConversationService) sendLatestStatus(ctx context.Context, channel, recipient string, user store.User) error {
	payments, err := s.store.RecentPaymentsForUser(ctx, user.ID, 1)
	if err != nil {
		return err
	}
	if len(payments) == 0 {
		return s.sendText(ctx, channel, recipient, "You don't have any Faya payments yet. Choose Make payment to try one.")
	}
	payment := payments[0]
	return s.sendText(ctx, channel, recipient,
		fmt.Sprintf("Latest Xego payment\n\nMerchant: %s\nAmount: %s\nStatus: %s\nReceipt/status: %s/receipts/%s",
			payment.MerchantName, domain.FormatNGN(payment.AmountKobo), strings.ToUpper(string(payment.Status)),
			s.cfg.BaseURL, payment.ReceiptToken))
}

func (s *ConversationService) rejectedPhoneMessage() string {
	numbers := s.AcceptedInvoiceNumbers()
	if len(numbers) == 0 {
		return "That phone number is not accepted for invoices."
	}
	var b strings.Builder
	b.WriteString("That phone number is not on the accepted list. Allowed numbers:\n")
	for _, n := range numbers {
		b.WriteString(n)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s *ConversationService) resetWithMessage(ctx context.Context, channel, recipient string, user store.User, session store.Session, body string) error {
	session.State, session.Data = "menu", map[string]string{}
	if err := s.saveSession(ctx, session); err != nil {
		return err
	}
	return s.sendText(ctx, channel, recipient, body)
}

// handleCancel is the global CANCEL interrupt. It abandons any in-flight
// payment (draft/awaiting/initialized/pending → abandoned, including a
// purchase abandoned from a confirm_session_switch dialog), cancels an open
// browser flow whose link is parked on this chat session, and returns the
// session to the empty/idle state (menu + clean data) with a quiet ack — no
// menu dump. It runs before the onboarding gate, so signup/registration
// blocks can be bailed out of too.
func (s *ConversationService) handleCancel(ctx context.Context, channel, recipient string, user store.User, session store.Session) error {
	s.abandonSessionPayment(ctx, user, session)
	if session.State == "web_flow_active" {
		if token := strings.TrimSpace(session.Data["web_flow_token"]); token != "" {
			if err := s.store.AbandonWebFlow(ctx, token); err != nil {
				slog.Warn("abandon web flow on cancel", "token", token, "error", err)
			}
		}
	}
	return s.resetWithMessage(ctx, channel, recipient, user, session, "Cancelled. Nothing is in progress.")
}

func (s *ConversationService) sessionMerchantAndAmount(ctx context.Context, session store.Session) (store.Merchant, int64, error) {
	merchant, err := s.store.MerchantBySlug(ctx, session.Data["merchant_slug"])
	if err != nil {
		return store.Merchant{}, 0, err
	}
	amount, err := strconv.ParseInt(session.Data["amount_kobo"], 10, 64)
	if err != nil || amount <= 0 {
		return store.Merchant{}, 0, fmt.Errorf("invalid session amount")
	}
	return merchant, amount, nil
}

func (s *ConversationService) paymentFromSession(ctx context.Context, user store.User, session store.Session) (store.PaymentView, error) {
	paymentID, err := uuid.Parse(session.Data["payment_id"])
	if err != nil {
		return store.PaymentView{}, err
	}
	payment, err := s.store.PaymentByID(ctx, paymentID)
	if err != nil {
		return store.PaymentView{}, err
	}
	if payment.UserID != user.ID {
		return store.PaymentView{}, fmt.Errorf("payment does not belong to user")
	}
	return payment, nil
}

func (s *ConversationService) thriftContributionFromSession(ctx context.Context, session store.Session) (store.ThriftContributionView, error) {
	id, err := uuid.Parse(session.Data["thrift_contribution_id"])
	if err != nil {
		return store.ThriftContributionView{}, err
	}
	return s.store.ThriftContributionByID(ctx, id)
}

func (s *ConversationService) abandonSessionPayment(ctx context.Context, user store.User, session store.Session) {
	payment, err := s.paymentFromSession(ctx, user, session)
	if err != nil {
		if raw := session.Data["prev_data"]; raw != "" {
			var prevData map[string]string
			if json.Unmarshal([]byte(raw), &prevData) == nil {
				if pid, ok := prevData["payment_id"]; ok {
					if id, pErr := uuid.Parse(pid); pErr == nil {
						if p, fErr := s.store.PaymentByID(ctx, id); fErr == nil && p.UserID == user.ID {
							switch p.Status {
							case domain.StatusDraft, domain.StatusAwaitingConfirmation, domain.StatusInitialized, domain.StatusPending:
								_, _ = s.store.TransitionPayment(ctx, p.ID, domain.StatusAbandoned, "conversation.cancel", map[string]any{"reason": "customer_cancelled"})
							}
						}
					}
				}
			}
		}
		return
	}
	switch payment.Status {
	case domain.StatusDraft, domain.StatusAwaitingConfirmation, domain.StatusInitialized, domain.StatusPending:
		_, _ = s.store.TransitionPayment(ctx, payment.ID, domain.StatusAbandoned, "conversation.cancel", map[string]any{"reason": "customer_cancelled"})
	}
}

func appendPickerNavigation(rows []ports.InteractiveRow, prefix string, page int, hasMore bool) []ports.InteractiveRow {
	if page > 0 {
		rows = append(rows, ports.InteractiveRow{
			ID:          prefix + strconv.Itoa(page-1),
			Title:       "Previous page",
			Description: "Show earlier options",
		})
	}
	if hasMore {
		rows = append(rows, ports.InteractiveRow{
			ID:          prefix + strconv.Itoa(page+1),
			Title:       "Next page",
			Description: "Show more options",
		})
	}
	return rows
}

func parsePickerPage(value string) int {
	page, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0
	}
	return normalizePickerPage(page)
}

func normalizePickerPage(page int) int {
	if page < 0 {
		return 0
	}
	return page
}

func newEmailCode() (string, error) {
	value, err := cryptorand.Int(cryptorand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", value.Int64()), nil
}

// emailCodeDigest returns the keyed digest used to verify a submitted
// confirmation code against its stored bcrypt hash.
func emailCodeDigest(email, code string) []byte {
	digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email)) + ":" + normalizeEmailCode(code)))
	return digest[:]
}

// emailCodeHash returns a salted, slow hash of the email-bound confirmation
// code. bcrypt embeds its own per-code salt, so equal codes for different
// users yield different hashes and offline brute force of a leaked database
// is not practical.
func emailCodeHash(email, code string) ([]byte, error) {
	return bcrypt.GenerateFromPassword(emailCodeDigest(email, code), bcrypt.DefaultCost)
}

// linkCodeDigest returns the keyed digest used to verify a submitted account
// link code against its stored bcrypt hash.
func linkCodeDigest(phone, code string) []byte {
	digest := sha256.Sum256([]byte(normalizePhone(phone) + ":" + normalizeEmailCode(code)))
	return digest[:]
}

// linkCodeHash returns a salted, slow hash of a phone-bound account link code.
func linkCodeHash(phone, code string) ([]byte, error) {
	return bcrypt.GenerateFromPassword(linkCodeDigest(phone, code), bcrypt.DefaultCost)
}

// linkCodeHashInput is the keyed digest used for cross-channel link codes shown
// by one account and entered on another.
func linkCodeHashInput(code string) string {
	digest := sha256.Sum256([]byte("xego-link-code:" + normalizeEmailCode(code)))
	return fmt.Sprintf("%x", digest[:])
}

func normalizeEmailCode(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if r >= '0' && r <= '9' {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func truncateInteractiveTitle(value string) string {
	return truncateRunes(strings.TrimSpace(value), 24)
}

func truncateInteractiveDescription(value string) string {
	return truncateRunes(strings.TrimSpace(value), 72)
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit <= 1 {
		return string(runes[:limit])
	}
	return string(runes[:limit-1]) + "\u2026"
}

// sessionSwitchable reports whether the current session is an active flow
// that a new service request should ask about switching from. The menu and a
// blank state are idle, and confirm_session_switch is already prompting.
func sessionSwitchable(state string) bool {
	switch state {
	case "", "menu", "confirm_session_switch":
		return false
	default:
		return true
	}
}

// serviceSwitchIntent detects an input that starts a distinct Xego service
// while another session is active. It mirrors handleMenu's vocabulary for
// both free-text commands and interactive row selections; the returned type
// distinguishes "back to main menu" (a cancel) from a new service. The actual
// routing stays in handleMenu so detection and routing can never drift.
func serviceSwitchIntent(input string) (string, string) {
	lower := strings.ToLower(strings.TrimSpace(input))
	switch lower {
	case "pay", "make payment", "menu_pay":
		return "pay", ""
	case "pay individual", "send money", "menu_pay_individual":
		return "individual_pay", ""
	case "fund wallet", "top up", "wallet top up", "add money", "wallet_add_money":
		return "topup", ""
	case "my wallet", "wallet", "menu_fund_wallet":
		return "wallet", ""
	case "cash out", "cashout", "withdraw", "withdraw to bank", "send to bank", "bank withdrawal", "wallet_cash_out", "menu_withdraw":
		return "withdraw", ""
	case "request card", "physical card", "debit card", "get card", "new card", "menu_card":
		return "card_request", ""
	case "my card", "card status", "where is my card", "menu_card_status":
		return "card_status", ""
	case "buy data", "data", "menu_buy_data":
		return "data", ""
	case "register merchant", "register business", "merchant registration", "menu_register_merchant":
		return "merchant_register", ""
	case "generate invoice", "create invoice", "menu_generate_invoice":
		return "invoice_create", ""
	case "become individual", "individual", "menu_become_individual", "verify id":
		return "individual_upgrade", ""
	case "create thrift", "create group", "menu_create_thrift":
		return "thrift_create", ""
	case "join thrift", "join group", "menu_join_thrift":
		return "thrift_join", ""
	case "thrift dashboard", "my groups", "menu_thrift_dashboard":
		return "thrift_dashboard", ""
	case "thrift", "thrift contributions", "menu_thrift_services":
		return "thrift_contributions", ""
	case "programme funds", "program funds", "my programme funds", "menu_programs":
		return "program_funds", ""
	case "edit thrift", "edit group", "menu_edit_thrift":
		return "thrift_edit", ""
	case "merchant services", "merchant tools", "menu_merchant_services":
		return "merchant_services", ""
	case "merchant dashboard", "dashboard", "menu_merchant_dashboard":
		return "merchant_dashboard", ""
	case "kyb status", "menu_kyb_status":
		return "kyb_status", ""
	case "request kyb upgrade", "request upgrade", "menu_kyb_request":
		return "kyb_request", ""
	case "history", "recent transactions", "my details", "my account", "menu_history", "menu_my_details", "my limits", "limits", "menu_my_limits":
		return "my_details", ""
	case "link accounts", "connect accounts", "menu_link_accounts", "link":
		return "link_accounts", ""
	case "ask faya", "ask xego", "ai", "assistant", "menu_ai":
		return "ai", ""
	case "complete profile", "profile", "menu_profile":
		return "profile", ""
	case "status", "check payment status", "menu_status":
		return "status", ""
	case "help", "menu_help":
		return "help", ""
	case "menu_main", "main menu", "back":
		return "menu", ""
	}
	if ref, ok := invoiceReferenceFromPAY(input); ok {
		return "invoice_payment", ref
	}
	if strings.HasPrefix(lower, "pay_invoice:") {
		ref := strings.TrimSpace(input[len("pay_invoice:"):])
		if ref != "" {
			return "invoice_payment", ref
		}
	}
	if code, ok := thriftContributeNameFromInput(input); ok {
		return "thrift_contribution", code
	}
	if code, ok := thriftJoinNameFromInput(input); ok {
		return "thrift_join", code
	}
	if code, ok := thriftActivateNameFromInput(input); ok {
		return "thrift_activate", code
	}
	if strings.HasPrefix(lower, "thrift_select:") {
		if name := strings.TrimSpace(input[len("thrift_select:"):]); name != "" {
			return "thrift_dashboard", name
		}
	}
	if strings.HasPrefix(lower, "thrift_edit:") {
		if name := strings.TrimSpace(input[len("thrift_edit:"):]); name != "" {
			return "thrift_edit", name
		}
	}
	return "", ""
}

func describeCurrentFlow(session store.Session) string {
	switch session.State {
	case "select_payment_method":
		merchant := session.Data["merchant_slug"]
		amount := session.Data["amount_kobo"]
		if amount != "" {
			if kobo, err := strconv.ParseInt(amount, 10, 64); err == nil {
				return fmt.Sprintf("selecting payment method for %s to %s", domain.FormatNGN(kobo), merchant)
			}
		}
		return fmt.Sprintf("selecting a payment method for %s", merchant)
	case "confirm_payment":
		merchant := session.Data["merchant_slug"]
		amount := session.Data["amount_kobo"]
		if amount != "" {
			if kobo, err := strconv.ParseInt(amount, 10, 64); err == nil {
				return fmt.Sprintf("confirming card payment of %s to %s", domain.FormatNGN(kobo), merchant)
			}
		}
		return fmt.Sprintf("confirming a card payment to %s", merchant)
	case "invoice_pay_amount", "invoice_pay_method":
		ref := session.Data["invoice_reference"]
		if ref != "" {
			return fmt.Sprintf("paying invoice %s", ref)
		}
		return "paying an invoice"
	case "thrift_pay_method":
		name := session.Data["thrift_name"]
		if name != "" {
			return fmt.Sprintf("paying a thrift contribution to %s", name)
		}
		return "paying a thrift contribution"
	case "select_data_payment_method":
		return "purchasing mobile data"
	case "pay_individual_method":
		phone := session.Data["recipient_phone"]
		if phone != "" {
			return fmt.Sprintf("sending money to %s", phone)
		}
		return "sending money to an individual"
	case "wallet_topup_amount", "wallet_topup_method":
		return "funding the Xego wallet"
	default:
		return flowStateLabel(session.State)
	}
}

// flowStateLabel gives a readable, terse description of an active FSM state
// for the session-switch prompt. It covers every dispatched state; unknown
// states fall back to a generic phrase.
func flowStateLabel(state string) string {
	switch {
	case strings.HasPrefix(state, "select_merchant"), strings.HasPrefix(state, "select_service"),
		strings.HasPrefix(state, "select_event"), strings.HasPrefix(state, "enter_amount"),
		strings.HasPrefix(state, "enter_service"), strings.HasPrefix(state, "collect_custom"),
		strings.HasPrefix(state, "confirm_service"):
		return "selecting a merchant and amount to pay"
	case strings.HasPrefix(state, "wallet_withdraw"):
		return "cashing out to a bank account"
	case strings.HasPrefix(state, "card_request"):
		return "requesting a physical card"
	case strings.HasPrefix(state, "wallet_topup"):
		return "adding money to your wallet"
	case strings.HasPrefix(state, "pay_individual_"):
		return "sending money to an individual"
	case strings.HasPrefix(state, "onboard"):
		return "setting up your profile"
	case strings.HasPrefix(state, "individual_"):
		return "verifying your individual profile"
	case strings.HasPrefix(state, "merchant_register"):
		return "registering your business"
	case strings.HasPrefix(state, "thrift_"):
		return "setting up or managing a thrift group"
	case strings.HasPrefix(state, "invoice_"):
		return "creating an invoice"
	case strings.HasPrefix(state, "invoice_pay"):
		return "paying an invoice"
	case strings.HasPrefix(state, "select_data"), strings.HasPrefix(state, "enter_data"),
		strings.HasPrefix(state, "confirm_data"), strings.HasPrefix(state, "await_data"):
		return "buying mobile data"
	case strings.HasPrefix(state, "kyb_request"):
		return "requesting a business tier upgrade"
	case state == "web_flow_active":
		return "completing a request in your browser"
	case state == "ai_assistant":
		return "chatting with the Xego assistant"
	case strings.HasPrefix(state, "link_"):
		return "linking your accounts"
	default:
		return "in a payment flow"
	}
}

func (s *ConversationService) redispatchToState(ctx context.Context, channel, recipient string, user store.User, session store.Session) error {
	switch session.State {
	case "select_payment_method":
		merchant, amount, err := s.sessionMerchantAndAmount(ctx, session)
		if err != nil {
			return s.sendText(ctx, channel, recipient, "That payment session expired. Please start again.")
		}
		return s.sendPaymentMethods(ctx, channel, recipient, user, merchant, amount)
	case "confirm_payment":
		merchant, amount, err := s.sessionMerchantAndAmount(ctx, session)
		if err != nil {
			return s.sendText(ctx, channel, recipient, "That payment session expired. Please start again.")
		}
		return s.sendCardReview(ctx, channel, recipient, merchant, amount)
	case "invoice_pay_amount":
		invoice, err := s.store.InvoiceByReference(ctx, session.Data["invoice_reference"])
		if err != nil {
			return s.sendText(ctx, channel, recipient, "That invoice session expired. Please start again.")
		}
		remaining := invoice.TotalKobo - invoice.AmountPaidKobo
		return s.sendText(ctx, channel, recipient,
			fmt.Sprintf("Invoice %s\n\nMerchant: %s\nTotal: %s\nPaid so far: %s\nRemaining: %s\n\nHow much would you like to pay now?\nSend FULL to pay the remaining balance, or enter a naira amount for a split/partial payment.",
				invoice.Reference, invoice.MerchantName, domain.FormatNGN(invoice.TotalKobo), domain.FormatNGN(invoice.AmountPaidKobo), domain.FormatNGN(remaining)))
	case "invoice_pay_method":
		invoice, err := s.store.InvoiceByReference(ctx, session.Data["invoice_reference"])
		if err != nil {
			return s.sendText(ctx, channel, recipient, "That invoice session expired. Please start again.")
		}
		amount, _ := strconv.ParseInt(session.Data["invoice_pay_amount_kobo"], 10, 64)
		return s.sendInvoicePayMethods(ctx, channel, recipient, user, invoice, amount)
	case "thrift_pay_method":
		contribution, err := s.thriftContributionFromSession(ctx, session)
		if err != nil {
			return s.sendText(ctx, channel, recipient, "That thrift session expired. Please start again.")
		}
		remembered := s.savedRailFor(ctx, user, uuid.Nil)
		body := fmt.Sprintf("Pay thrift contribution\n\nGroup: %s\nCycle: %d\nAmount: %s\n\nChoose a payment method.",
			contribution.GroupName, contribution.CycleNumber, domain.FormatNGN(contribution.AmountKobo))
		body += savedRailNoticeSuffix(remembered)
		return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
			To:   recipient,
			Body: body,
			Buttons: orderMethodButtonsByPreference(remembered, []ports.InteractiveButton{
				{ID: "method_card", Title: "Card checkout"},
				{ID: "method_bank_transfer", Title: "Bank transfer"},
				{ID: "method_wallet", Title: "Pay from wallet"},
				{ID: "cancel_payment", Title: "Cancel"},
			}),
		})
	case "pay_individual_method":
		return s.sendText(ctx, channel, recipient, "Individual payments use bank transfer or your wallet. Send *bank transfer* or *wallet* to proceed.")
	case "wallet_topup_amount":
		return s.startWalletTopup(ctx, channel, recipient, user, session)
	case "wallet_topup_method":
		amount, err := strconv.ParseInt(session.Data["amount_kobo"], 10, 64)
		if err != nil || amount <= 0 {
			return s.sendText(ctx, channel, recipient, "That top-up session expired. Please start again.")
		}
		return s.sendWalletTopupMethods(ctx, channel, recipient, user, amount)
	case "wallet_withdraw_amount":
		balance := int64(0)
		if wallet, err := s.store.WalletByOwner(ctx, store.WalletOwnerUser, user.ID); err == nil {
			balance, _ = s.store.WalletBalance(ctx, wallet.ID)
		}
		return s.sendText(ctx, channel, recipient,
			fmt.Sprintf("Cash out to a bank account\n\nWallet balance: %s\n\nEnter the amount you want to cash out in Naira (e.g. 5000). The NIP fee is deducted from this amount.", domain.FormatNGN(balance)))
	case "wallet_withdraw_bank":
		return s.sendText(ctx, channel, recipient,
			"Enter the destination bank name (e.g. Access, GTBank, Zenith) or bank code (e.g. 044):")
	case "wallet_withdraw_account":
		return s.sendText(ctx, channel, recipient,
			fmt.Sprintf("Bank: %s\n\nEnter the 10-digit account number you're cashing out to:", sessionBankLabel(session.Data)))
	case "wallet_withdraw_confirm":
		amountKobo := parseAmountKobo(session.Data["amount_kobo"])
		feeKobo := parseAmountKobo(session.Data["fee_kobo"])
		payoutKobo := parseAmountKobo(session.Data["payout_kobo"])
		return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
			To: recipient,
			Body: fmt.Sprintf("*Confirm cash-out*\n\nTo: %s\nBank: %s\nAccount: %s\n\nAmount debited from wallet: %s\nNIP fee: %s\nAmount sent to bank: %s\n\nCashing out debits your Faya wallet immediately. Cash out now?",
				session.Data["account_name"], sessionBankLabel(session.Data), session.Data["account_number"],
				domain.FormatNGN(amountKobo), domain.FormatNGN(feeKobo), domain.FormatNGN(payoutKobo)),
			Buttons: []ports.InteractiveButton{
				{ID: "confirm_cashout", Title: "Cash out"},
				{ID: "cancel_cashout", Title: "Cancel"},
			},
		})
	default:
		// State not backed by a re-renderable screen: the prompt already told
		// the customer what they were doing, so just confirm the session is
		// still active rather than falsely reporting it expired.
		return s.sendText(ctx, channel, recipient, "OK, staying on what you were doing. Type MENU to cancel it anytime.")
	}
}

func (s *ConversationService) ensureWalletPaymentPINWebFlow(ctx context.Context, channel, recipient string, user store.User, session store.Session, payment store.PaymentView) (string, error) {
	payload := map[string]string{
		"payment_id":    payment.ID.String(),
		"merchant_slug": payment.MerchantSlug,
		"amount_kobo":   strconv.FormatInt(payment.AmountKobo, 10),
		"provider":      ProviderWallet,
	}
	flow, err := s.store.MintWebFlow(ctx, user.ID, channel, WebFlowPay, payload, "wallet_pin", s.cfg.SessionTTL)
	if err != nil {
		return "", err
	}
	session.State = "web_flow_active"
	if session.Data == nil {
		session.Data = map[string]string{}
	}
	session.Data["web_flow_token"] = flow.Token
	if err := s.saveSession(ctx, session); err != nil {
		return "", err
	}
	return s.cfg.BaseURL + "/w/" + flow.Token, nil
}
