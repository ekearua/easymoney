package service

import (
	"context"
	"strings"

	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

func (s *ConversationService) handleMenu(ctx context.Context, channel, recipient string, user store.User, session store.Session, input string) error {
	if ref, ok := invoiceReferenceFromPAY(input); ok {
		if s.WebFlowEnabled(channel, WebFlowPayInvoice) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowPayInvoice, "", "", map[string]string{"invoice_reference": ref})
		}
		return s.startInvoicePayment(ctx, channel, recipient, user, session, ref)
	}
	if strings.HasPrefix(strings.ToLower(input), "pay_invoice:") {
		ref := strings.TrimSpace(input[len("pay_invoice:"):])
		if ref != "" {
			if s.WebFlowEnabled(channel, WebFlowPayInvoice) {
				return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowPayInvoice, "", "", map[string]string{"invoice_reference": ref})
			}
			return s.startInvoicePayment(ctx, channel, recipient, user, session, ref)
		}
	}
	if code, ok := thriftJoinNameFromInput(input); ok {
		if s.WebFlowEnabled(channel, WebFlowThriftJoin) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowThriftJoin, "", "", map[string]string{"thrift_name": code})
		}
		return s.startThriftJoin(ctx, channel, recipient, user, session, code)
	}
	if code, ok := thriftActivateNameFromInput(input); ok {
		// Choosing the payout rotation needs coordination, not a form: it stays
		// in chat on all channels.
		return s.startThriftActivation(ctx, channel, recipient, user, session, code)
	}
	if code, ok := thriftContributeNameFromInput(input); ok {
		if s.WebFlowEnabled(channel, WebFlowThriftContribute) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowThriftContribute, "", "", map[string]string{"thrift_name": code})
		}
		return s.startThriftContribution(ctx, channel, recipient, user, session, code)
	}
	if strings.HasPrefix(strings.ToLower(input), "thrift_select:") {
		name := strings.TrimSpace(input[len("thrift_select:"):])
		group, err := s.store.ThriftGroupByName(ctx, name)
		if err != nil {
			return s.sendThriftDashboard(ctx, channel, recipient, user)
		}
		return s.sendThriftDetails(ctx, channel, recipient, user, group)
	}
	if strings.HasPrefix(strings.ToLower(input), "thrift_edit:") {
		name := strings.TrimSpace(input[len("thrift_edit:"):])
		group, err := s.store.ThriftGroupByName(ctx, name)
		if err != nil {
			return s.startThriftEdit(ctx, channel, recipient, user, session)
		}
		session.State = "thrift_edit_field"
		session.Data = map[string]string{"thrift_edit_id": group.ID.String(), "thrift_name": group.Name, "edit_changes": ""}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendThriftEditMenu(ctx, channel, recipient, group)
	}
	switch strings.ToLower(input) {
	case "menu_main", "main menu", "back":
		return s.sendMenu(ctx, channel, recipient, user)
	case "pay", "menu_pay", "make payment":
		if s.WebFlowEnabled(channel, WebFlowPay) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowPay, "", "", nil)
		}
		session.State = "select_merchant"
		session.Data = map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendMerchantPicker(ctx, channel, recipient, user, "", 0)
	case "pay individual", "menu_pay_individual", "send money":
		if s.WebFlowEnabled(channel, WebFlowIndividualPay) {
			if !s.userIsApprovedIndividual(ctx, user) {
				// Level 2 is required to send money to individuals: offer the
				// verification flow instead of a dead-end message.
				return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowIndividualUpgrade,
					"Complete individual verification (CBN Tier 2) before sending money to other individuals.", "Verify profile", nil)
			}
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowIndividualPay, "", "", nil)
		}
		return s.startPayIndividual(ctx, channel, recipient, user, session)
	case "send cash", "cash pickup", "send cash for pickup", "send to agent", "pay agent", "cash pickup at agent":
		return s.startSendToAgent(ctx, channel, recipient, user, session)
	case "otp", "get otp", "request otp", "pickup otp":
		return s.requestRemittanceOTP(ctx, channel, recipient, user, session)
	case "request card", "physical card", "debit card", "get card", "new card", "menu_card":
		return s.startCardRequest(ctx, channel, recipient, user, session)
	case "my card", "card status", "where is my card", "menu_card_status":
		return s.sendCardRequestStatus(ctx, channel, recipient, user)
	case "fund wallet", "top up", "wallet top up", "add money", "wallet_add_money":
		if s.WebFlowEnabled(channel, WebFlowTopup) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowTopup, "", "", nil)
		}
		return s.startWalletTopup(ctx, channel, recipient, user, session)
	case "my wallet", "wallet", "menu_fund_wallet":
		return s.sendWalletMenu(ctx, channel, recipient, user)
	case "cash out", "cashout", "withdraw", "withdraw to bank", "send to bank", "bank withdrawal", "wallet_cash_out", "menu_withdraw":
		return s.startWalletCashOut(ctx, channel, recipient, user, session)
	case "data", "menu_buy_data", "buy data":
		if s.WebFlowEnabled(channel, WebFlowData) {
			intro := ""
			if channel == ChannelTelegram {
				intro = "Buy data on a web page (Telegram): pick network, plan, and phone number there. Reply here anytime if you need help."
			}
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowData, intro, "", nil)
		}
		session.State = "select_data_network"
		session.Data = map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendDataNetworks(ctx, channel, recipient)
	case "register merchant", "register business", "merchant registration", "menu_register_merchant":
		if !s.cfg.EmailConfirmationEnabled {
			return s.sendText(ctx, channel, recipient, "Merchant registration is not accepting email-verified requests right now. Please try again later.")
		}
		if s.WebFlowEnabled(channel, WebFlowMerchantRegister) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowMerchantRegister, "", "", nil)
		}
		session.Data = map[string]string{}
		email := strings.TrimSpace(user.Email)
		if email == "" {
			session.State = "merchant_register_email"
			if err := s.saveSession(ctx, session); err != nil {
				return err
			}
			return s.sendText(ctx, channel, recipient, "Let's register your business for review.\n\nFirst, send the email address we should verify and use for merchant updates.")
		}
		session.State = "merchant_register_email_code"
		session.Data["email"] = email
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.startEmailConfirmation(ctx, channel, recipient, user.ID, email)
	case "merchant services", "merchant tools", "menu_merchant_services":
		if s.WebFlowEnabled(channel, WebFlowMerchantHub) {
			intro := "Merchant tools on the web: register business, create invoice, dashboard, KYB status, or request upgrade."
			if channel == ChannelTelegram {
				intro = "Merchant tools (open webpage):\n• Register business\n• Create invoice\n• Dashboard\n• KYB status\n• Request upgrade\n\nTap the link to open the page. You can also type a command here (e.g. `register business`, `create invoice`)."
				_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowMerchantHub, intro, "Open merchant tools", nil)
				return err
			}
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowMerchantHub, intro, "Open merchant tools", nil)
		}
		return s.sendMerchantServicesMenu(ctx, channel, recipient)
	case "become individual", "individual", "menu_become_individual":
		if s.WebFlowEnabled(channel, WebFlowIndividualUpgrade) && user.AccountLevel != "merchant" {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowIndividualUpgrade, "", "", nil)
		}
		return s.startIndividualUpgrade(ctx, channel, recipient, user, session)
	case "thrift", "thrift contributions", "menu_thrift_services":
		if s.WebFlowEnabled(channel, WebFlowThriftHub) {
			intro := "Thrift on the web: create/join group, contribute, edit, or view your groups."
			if channel == ChannelTelegram {
				intro = "Thrift (open webpage):\n• Become individual\n• Create group\n• Join group\n• Edit group\n• My groups\n\nTap the link to open the page. You can also type commands here (e.g. `join thrift`, `create group`)."
				_, err := s.StartWebFlowLink(ctx, channel, recipient, user, WebFlowThriftHub, intro, "Open thrift", nil)
				return err
			}
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowThriftHub, intro, "Open thrift", nil)
		}
		return s.sendThriftMenu(ctx, channel, recipient)
	case "create thrift", "create group", "menu_create_thrift":
		if s.WebFlowEnabled(channel, WebFlowThriftCreate) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowThriftCreate, "", "", nil)
		}
		return s.startThriftCreation(ctx, channel, recipient, user, session)
	case "join thrift", "join group", "menu_join_thrift":
		if s.WebFlowEnabled(channel, WebFlowThriftJoin) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowThriftJoin, "", "", nil)
		}
		session.State, session.Data = "thrift_join_code", map[string]string{}
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendText(ctx, channel, recipient, "Send the thrift group name to join. Example: JOIN Office Pool")
	case "programme funds", "program funds", "my programme funds", "menu_programs":
		return s.sendProgramFunds(ctx, channel, recipient, user)
	case "thrift dashboard", "my groups", "menu_thrift_dashboard":
		return s.sendThriftDashboard(ctx, channel, recipient, user)
	case "edit thrift", "edit group", "menu_edit_thrift":
		return s.startThriftEdit(ctx, channel, recipient, user, session)
	case "generate invoice", "menu_generate_invoice", "invoice":
		if s.WebFlowEnabled(channel, WebFlowInvoiceCreate) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowInvoiceCreate, "", "", nil)
		}
		return s.startInvoiceGeneration(ctx, channel, recipient, user, session)
	case "kyb status", "menu_kyb_status":
		return s.handleMerchantKYBStatus(ctx, channel, recipient, user)
	case "request kyb upgrade", "menu_kyb_request", "request upgrade":
		if s.WebFlowEnabled(channel, WebFlowKYBRequest) {
			return s.StartWebFlow(ctx, channel, recipient, user, session, WebFlowKYBRequest, "", "", nil)
		}
		return s.startKYBUpgradeRequest(ctx, channel, recipient, user, session)
	case "merchant dashboard", "dashboard", "menu_merchant_dashboard":
		return s.sendMerchantDashboard(ctx, channel, recipient, user)
	case "status", "menu_status", "check payment status":
		return s.sendLatestStatus(ctx, channel, recipient, user)
	case "history", "menu_history", "recent transactions", "my details", "my account", "menu_my_details", "my limits", "menu_my_limits", "limits":
		return s.handleMyDetails(ctx, channel, recipient, user, session)
	case "forget saved methods", "forget saved payment methods", "stop remembering me", "menu_forget_saved_methods":
		return s.forgetSavedMethods(ctx, channel, recipient, user)
	case "link accounts", "menu_link_accounts", "connect accounts", "link":
		return s.startLinkAccounts(ctx, channel, recipient, user, session)
	case "complete profile", "menu_profile", "profile":
		return s.startProfileCompletion(ctx, channel, recipient, user, session)
	case "help", "menu_help":
		return s.sendHelp(ctx, channel, recipient)
	case "ask faya", "ask xego", "menu_ai", "ai", "assistant":
		if s.chatAI == nil || !s.cfg.AIEnabled {
			return s.sendText(ctx, channel, recipient, "AI assistant is not available right now. Type MENU to see your options.")
		}
		session.State = "ai_assistant"
		if err := s.saveSession(ctx, session); err != nil {
			return err
		}
		return s.sendText(ctx, channel, recipient, "I'm Faya's AI assistant. Ask me anything about payments, data, or thrift groups. Type MENU to exit.")
	default:
		return s.sendMenu(ctx, channel, recipient, user)
	}
}

// sendMenu shows the concise main menu. Programme funds appears only for users
// with an active enrollment; incomplete profiles and account linking reuse the
// My account slot to stay within WhatsApp's ten-row limit.
func (s *ConversationService) sendMenu(ctx context.Context, channel, recipient string, user store.User) error {
	hasProgramEnrollment, err := s.store.HasActiveProgramEnrollment(ctx, user.ID)
	if err != nil {
		return err
	}
	rows := menuRowsFor(user, hasProgramEnrollment)
	if link := linkAccountsRowFor(s.cfg.LinkAccountsEnabled); link != nil {
		for i, row := range rows {
			if row.ID == "menu_my_details" {
				rows[i] = *link
				break
			}
		}
	}
	return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
		To:          recipient,
		Body:        "What would you like to do?",
		ButtonLabel: "Menu",
		Sections: []ports.InteractiveSection{{
			Title: "Faya",
			Rows:  rows,
		}},
	})
}

func menuRowsFor(user store.User, hasProgramEnrollment bool) []ports.InteractiveRow {
	rows := mainMenuRows()
	if hasProgramEnrollment {
		for i, row := range rows {
			if row.ID == "menu_my_details" {
				rows = append(rows, ports.InteractiveRow{})
				copy(rows[i+1:], rows[i:])
				rows[i] = ports.InteractiveRow{
					ID:    "menu_programs",
					Title: "Programme funds",
				}
				break
			}
		}
	}
	// Optional rows swap into a fixed slot so WhatsApp's 10-row cap is
	// preserved: "Complete profile" replaces "My details" until profile is
	// done; "Link accounts" replaces it once linked channels can be merged
	// into a WhatsApp account.
	if user.DisplayName == "" || user.Email == "" {
		for i, row := range rows {
			if row.ID == "menu_my_details" {
				rows[i] = ports.InteractiveRow{ID: "menu_profile", Title: "Complete profile"}
				break
			}
		}
		return rows
	}
	return rows
}

// linkAccountsRowFor surfaces the account-linking row in place of the rarely
// used "My details" item when the feature is enabled and the profile is filled.
func linkAccountsRowFor(enabled bool) *ports.InteractiveRow {
	if !enabled {
		return nil
	}
	return &ports.InteractiveRow{ID: "menu_link_accounts", Title: "Link accounts"}
}

func (s *ConversationService) sendMerchantServicesMenu(ctx context.Context, channel, recipient string) error {
	return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
		To:          recipient,
		Body:        "Register a business or manage merchant tools.",
		ButtonLabel: "Merchants",
		Sections: []ports.InteractiveSection{{
			Title: "Merchants",
			Rows:  merchantServicesRows(),
		}},
	})
}

func (s *ConversationService) sendThriftMenu(ctx context.Context, channel, recipient string) error {
	return s.sendInteractive(ctx, channel, ports.InteractiveMessage{
		To:          recipient,
		Body:        "Create or manage a thrift group.",
		ButtonLabel: "Thrift",
		Sections: []ports.InteractiveSection{{
			Title: "Thrift",
			Rows:  thriftMenuRows(),
		}},
	})
}

func mainMenuRows() []ports.InteractiveRow {
	return []ports.InteractiveRow{
		{ID: "menu_pay", Title: "Pay", Description: "A merchant"},
		{ID: "menu_pay_individual", Title: "Send money", Description: "To a person"},
		{ID: "menu_fund_wallet", Title: "Wallet", Description: "Add or withdraw"},
		{ID: "menu_buy_data", Title: "Buy data"},
		{ID: "menu_merchant_services", Title: "Merchant tools", Description: "Register, invoices"},
		{ID: "menu_thrift_services", Title: "Thrift", Description: "Groups and contributions"},
		{ID: "menu_my_details", Title: "My account", Description: "History and limits"},
		{ID: "menu_ai", Title: "Ask Faya", Description: "Assistant"},
		{ID: "menu_help", Title: "Help", Description: "Commands and tips"},
	}
}

func merchantServicesRows() []ports.InteractiveRow {
	return []ports.InteractiveRow{
		{ID: "menu_register_merchant", Title: "Register business", Description: "Submit for review"},
		{ID: "menu_generate_invoice", Title: "Create invoice"},
		{ID: "menu_merchant_dashboard", Title: "Dashboard"},
		{ID: "menu_kyb_status", Title: "KYB status"},
		{ID: "menu_kyb_request", Title: "Request upgrade"},
		{ID: "menu_main", Title: "Main menu"},
	}
}

func thriftMenuRows() []ports.InteractiveRow {
	return []ports.InteractiveRow{
		{ID: "menu_become_individual", Title: "Become individual", Description: "Required for thrift"},
		{ID: "menu_create_thrift", Title: "Create group"},
		{ID: "menu_join_thrift", Title: "Join group"},
		{ID: "menu_edit_thrift", Title: "Edit group", Description: "Before it starts"},
		{ID: "menu_thrift_dashboard", Title: "My groups"},
		{ID: "menu_main", Title: "Main menu"},
	}
}

// menuRowCovers reports whether the given interactive row id is matched by an
// explicit case in handleMenu. Row ids that fall through dispatch end up in
// the default branch, which re-sends the menu — the source of the duplicate
// "Open menu" returning users see. Keep this list in step with the switch in
// handleMenu.
func menuRowCovers(id string) bool {
	switch id {
	case "menu_pay":
		return true
	case "menu_pay_individual":
		return true
	case "menu_fund_wallet":
		return true
	case "wallet_add_money":
		return true
	case "wallet_cash_out":
		return true
	case "menu_buy_data":
		return true
	case "menu_merchant_services":
		return true
	case "menu_thrift_services":
		return true
	case "menu_programs":
		return true
	case "menu_my_details":
		return true
	case "menu_link_accounts":
		return true
	case "menu_profile":
		return true
	case "menu_ai":
		return true
	case "menu_help":
		return true
	case "menu_main":
		return true
	case "menu_register_merchant":
		return true
	case "menu_generate_invoice":
		return true
	case "menu_merchant_dashboard":
		return true
	case "menu_kyb_status":
		return true
	case "menu_kyb_request":
		return true
	case "menu_become_individual":
		return true
	case "menu_create_thrift":
		return true
	case "menu_join_thrift":
		return true
	case "menu_edit_thrift":
		return true
	case "menu_thrift_dashboard":
		return true
	default:
		return false
	}
}

func (s *ConversationService) sendHelp(ctx context.Context, channel, recipient string) error {
	body := strings.Join([]string{
		"Pay merchants, send money, buy data, or manage your wallet.",
		"",
		"MENU: main menu · BACK: previous step/menu where available · CANCEL: stop current flow.",
		"",
		"Thrift: JOIN <group>, START <group>, or CONTRIBUTE <group>.",
		"Create a group with: Name, Amount, Frequency, Members.",
		"",
		"Invoices: send one item per line as Name, Quantity, Price.",
		"SMS data: DATA <NETWORK> <PLAN_CODE> <PHONE>.",
		"",
		"For bank transfer, send the exact amount to the account shown. We'll confirm when it matches.",
		"",
		"Never send card details, PINs, CVVs, or OTPs in chat. Type MENU for the main menu.",
	}, "\n")
	return s.sendText(ctx, channel, recipient, body)
}
