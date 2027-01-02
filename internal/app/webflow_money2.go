package app

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

// =========================================================================
// pay_invoice — a customer paying an invoice (full or partial)
// =========================================================================

func (a *App) wfPayInvoiceStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	invoice, err := a.store.InvoiceByReference(r.Context(), flow.Payload["invoice_reference"])
	if err != nil {
		page.Title = "Invoice not found"
		page.Intro = "This invoice is no longer available. Open Xego on WhatsApp and send PAY followed by the reference to retry."
		page.Done = true
		return page, nil
	}
	remaining := invoice.TotalKobo - invoice.AmountPaidKobo
	merchant, _ := a.store.MerchantByID(r.Context(), invoice.MerchantID)
	allowPartial := merchant.AllowPartialPayments
	switch flow.Step {
	case "", "amount":
		if flow.Step == "" {
			return a.wfPayInvoiceOnePage(r, flow, invoice, remaining, allowPartial), nil
		}
		page.Title = "Pay invoice " + invoice.Reference
		page.Review = []webFlowLine{
			{Term: "Merchant", Desc: invoice.MerchantName},
			{Term: "Total", Desc: domain.FormatNGN(invoice.TotalKobo)},
			{Term: "Paid so far", Desc: domain.FormatNGN(invoice.AmountPaidKobo)},
			{Term: "Remaining", Desc: domain.FormatNGN(remaining)},
		}
		if !allowPartial {
			// Merchant resolved full-payment-only; do not ask payer to choose amount.
			page.Intro = "Pay the remaining balance below. Nothing is charged until you tap a payment method."
			page.Review = append(page.Review, webFlowLine{Term: "Amount due", Desc: domain.FormatNGN(remaining)})
			page.Actions = a.wfMethodButtons(r, flow, true)
			return page, nil
		}
		page.Intro = "How much would you like to pay now? Enter the full remaining balance or a partial amount for split payments."
		page.Fields = []webFlowField{{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true, Hint: "Send the remaining balance to pay in full"}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "review":
		amount := wfInt(flow.Payload["invoice_pay_amount_kobo"])
		page.Title = "Review invoice payment"
		page.Review = []webFlowLine{
			{Term: "Invoice", Desc: invoice.Reference},
			{Term: "Merchant", Desc: invoice.MerchantName},
			{Term: "Paying now", Desc: domain.FormatNGN(amount)},
			{Term: "Remaining after", Desc: domain.FormatNGN(remaining - amount)},
		}
		page.Fields = nil
		charge := amount + service.XegoCollectionFee(a.cfg, "card", amount).FeeKobo
		page.Actions = []webFlowAction{
			{Name: service.ProviderInterswitch, Label: "Pay " + domain.FormatNGN(charge) + " with card"},
			{Name: service.ProviderBankTransfer, Label: "Bank transfer"},
			{Name: service.ProviderWallet, Label: "Pay from wallet"},
			{Name: "back", Label: "Back"},
		}
		return page, nil
	case "checkout", "done":
		return a.wfCheckoutPage(r, flow), nil
	}
	return page, fmt.Errorf("unknown pay_invoice step %q", flow.Step)
}

// wfPayInvoiceOnePage is the invoice flow's single-page fresh path: invoice
// facts, the amount field (prefilled with the remaining balance for a one-tap
// pay-in-full), and the payment rails together. Nothing is charged until a
// method button is tapped — the submit validates the amount first.
func (a *App) wfPayInvoiceOnePage(r *http.Request, flow store.WebFlow, invoice store.InvoiceView, remaining int64, allowPartial bool) webFlowPage {
	page := a.wfPage(flow)
	page.Title = "Pay invoice " + invoice.Reference
	page.Review = []webFlowLine{
		{Term: "Merchant", Desc: invoice.MerchantName},
		{Term: "Total", Desc: domain.FormatNGN(invoice.TotalKobo)},
		{Term: "Paid so far", Desc: domain.FormatNGN(invoice.AmountPaidKobo)},
		{Term: "Remaining", Desc: domain.FormatNGN(remaining)},
	}
	page.Intro = "Enter the full remaining balance or a partial amount for split payments, then choose how to pay below. Nothing is charged until you tap a payment method."
	amount := wfInt(flow.Payload["invoice_pay_amount_kobo"])
	field := webFlowField{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true, Hint: "Send the remaining balance to pay in full"}
	if amount > 0 {
		field.Value = wfKoboToNairaInput(amount)
	} else {
		// The balance is the overwhelmingly common case — prefill it so paying
		// in full is one tap. The customer can still edit it for a split.
		field.Value = wfKoboToNairaInput(remaining)
	}
	page.Fields = []webFlowField{field}
	page.Actions = a.wfMethodButtons(r, flow, true)
	return page
}

// wfPayInvoiceRuleError carries a merchant installment-rule violation so the
// one-page submit can render it as the form error.
type wfPayInvoiceRuleError struct{ msg string }

func (e *wfPayInvoiceRuleError) Error() string { return e.msg }

// wfPayInvoiceCreatePayment validates the merchant installment rules for the
// requested amount, drafts the collection payment against the chosen rail,
// and attaches it to the invoice. Both the legacy review step and the
// one-page fresh path draft payments through here so the rules cannot be
// bypassed by a reopened flow posting straight at the rail buttons.
func (a *App) wfPayInvoiceCreatePayment(r *http.Request, flow store.WebFlow, user store.User, invoice store.InvoiceView, amount int64, method string) (store.PaymentView, error) {
	merchant, err := a.store.MerchantBySlug(r.Context(), invoice.MerchantSlug)
	if err != nil {
		return store.PaymentView{}, errors.New("The merchant for this invoice is no longer available.")
	}
	if msg := a.wfInvoicePayRuleCheck(r, merchant, invoice, amount); msg != "" {
		return store.PaymentView{}, &wfPayInvoiceRuleError{msg: msg}
	}
	// A wallet tap funds from a restricted programme purse when one covers this
	// merchant and amount — the same seam the chat invoice rail uses — and
	// from the ordinary wallet otherwise. Invoices are charged exactly, so a
	// purse-funded invoice pays the merchant's amount with no fee on top.
	draftFn := func(amount int64) (store.PaymentView, error) {
		if method == service.ProviderWallet {
			return a.payments.CreatePurseOrWalletDraft(r.Context(), user, merchant, amount, flow.Channel, user.WhatsAppNumber)
		}
		return a.payments.CreateCollectionDraft(r.Context(), user, merchant, amount, method, flow.Channel, user.WhatsAppNumber)
	}
	payment, err := draftFn(amount)
	if err != nil {
		return store.PaymentView{}, errors.New(friendlyWebAllowanceError(err))
	}
	if err := a.store.CreateInvoicePayment(r.Context(), invoice.ID, payment.ID, user.ID, amount); err != nil {
		return store.PaymentView{}, errors.New("Could not attach this payment to the invoice.")
	}
	return payment, nil
}

func (a *App) wfPayInvoiceSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	invoice, err := a.store.InvoiceByReference(r.Context(), flow.Payload["invoice_reference"])
	if err != nil {
		return a.wfPageWithError(flow, page, "This invoice is no longer available."), nil
	}
	remaining := invoice.TotalKobo - invoice.AmountPaidKobo
	if remaining <= 0 {
		return a.wfPageWithError(flow, page, "This invoice is already fully paid."), nil
	}
	switch flow.Step {
	case "", "amount":
		merchant, err := a.store.MerchantBySlug(r.Context(), invoice.MerchantSlug)
		if err != nil {
			return a.wfPageWithError(flow, page, "The merchant for this invoice is no longer available."), nil
		}
		raw := strings.TrimSpace(r.FormValue("amount_kobo"))
		var amount int64
		if !merchant.AllowPartialPayments {
			// Merchant resolved full-payment-only; ignore any amount input.
			amount = remaining
		} else if strings.EqualFold(raw, "full") {
			amount = remaining
		} else {
			amount, err = domain.ParseNGNAmount(raw, a.cfg.PaymentMinKobo, remaining)
			if err != nil {
				return a.wfPageWithError(flow, page, "Enter an amount between "+domain.FormatNGN(a.cfg.PaymentMinKobo)+" and "+domain.FormatNGN(remaining)+", or FULL to pay the balance."), nil
			}
		}
		if msg := a.wfInvoicePayRuleCheck(r, merchant, invoice, amount); msg != "" {
			return a.wfPageWithError(flow, page, msg), nil
		}
		payload := clonePayload(flow.Payload)
		payload["invoice_pay_amount_kobo"] = strconv.FormatInt(amount, 10)
		// Merchant-resolved full-only flows (or fresh one-page) may submit a rail
		// button directly. When a provider action is posted, create payment now.
		if wfProviderValid(action, true) {
			method := action
			payment, err := a.wfPayInvoiceCreatePayment(r, flow, user, invoice, amount, method)
			if err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
				return a.wfRoutePaymentFailed(r, flow, user, err)
			}
			return nil, nil
		}
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action == "back" {
			a.wfAdvance(w, r, flow, "amount", flow.Payload)
			return nil, nil
		}
		method := action
		if !wfProviderValid(method, true) {
			return a.wfPageWithError(flow, page, "Choose a payment method."), nil
		}
		amount := wfInt(flow.Payload["invoice_pay_amount_kobo"])
		payment, err := a.wfPayInvoiceCreatePayment(r, flow, user, invoice, amount, method)
		if err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
			return a.wfRoutePaymentFailed(r, flow, user, err)
		}
		return nil, nil
	case "checkout", "done":
		if action == "change_method" {
			a.wfChangeMethod(w, r, flow)
			return nil, nil
		}
		http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
		return nil, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

func (a *App) wfInvoicePayRuleCheck(r *http.Request, merchant store.Merchant, invoice store.InvoiceView, amount int64) string {
	remaining := invoice.TotalKobo - invoice.AmountPaidKobo
	full := amount >= remaining
	if !merchant.AllowPartialPayments && !full {
		return "This merchant does not accept partial payments. Pay the remaining balance in full."
	}
	if full || !merchant.AllowPartialPayments {
		return ""
	}
	if merchant.MinInvoiceAmountKobo > 0 && invoice.TotalKobo < merchant.MinInvoiceAmountKobo {
		return fmt.Sprintf("This invoice is below the minimum of %s for installment payments. Pay in full.", domain.FormatNGN(merchant.MinInvoiceAmountKobo))
	}
	if merchant.UpfrontPercent > 0 && invoice.AmountPaidKobo == 0 {
		upfrontMin := invoice.TotalKobo * int64(merchant.UpfrontPercent) / 100
		if amount < upfrontMin {
			return fmt.Sprintf("The upfront payment must be at least %d%% of the invoice total (%s).", merchant.UpfrontPercent, domain.FormatNGN(upfrontMin))
		}
	}
	if merchant.MinInstallmentPercent > 0 && invoice.AmountPaidKobo > 0 {
		installMin := invoice.TotalKobo * int64(merchant.MinInstallmentPercent) / 100
		if amount < installMin {
			return fmt.Sprintf("Each installment must be at least %d%% of the invoice total (%s).", merchant.MinInstallmentPercent, domain.FormatNGN(installMin))
		}
	}
	if merchant.MaxInstallments > 0 {
		count, _ := a.store.CountInvoicePayments(r.Context(), invoice.ID)
		if count >= int64(merchant.MaxInstallments) {
			return fmt.Sprintf("This invoice has reached the maximum of %d installments. Pay the remaining balance in full.", merchant.MaxInstallments)
		}
	}
	return ""
}

// =========================================================================
// thrift_contribute — pay this cycle's contribution
// =========================================================================

func (a *App) wfThriftContribution(r *http.Request, flow store.WebFlow) (store.ThriftContributionView, error) {
	name := strings.TrimSpace(flow.Payload["thrift_name"])
	if name == "" {
		name = strings.TrimSpace(flow.Payload["group_name"])
	}
	if name == "" {
		return store.ThriftContributionView{}, fmt.Errorf("no thrift group selected")
	}
	contribution, err := a.store.CurrentThriftContributionForUser(r.Context(), name, flow.UserID)
	if err != nil {
		return store.ThriftContributionView{}, err
	}
	if contribution.Status == "paid" {
		return contribution, fmt.Errorf("your contribution for %s cycle %d is already paid", contribution.GroupName, contribution.CycleNumber)
	}
	return contribution, nil
}

func (a *App) wfThriftContributeStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	if flow.Step == "" || flow.Step == "group" {
		if flow.Step == "" {
			return a.wfThriftOnePage(r, flow, user)
		}
		opts, err := a.wfActiveContributionOptions(r, user)
		if err != nil {
			return page, err
		}
		if len(opts) == 0 {
			page.Title = "No active contributions"
			page.Intro = "You have no unpaid thrift contributions right now. When a group activates and your turn is due, Xego will let you know."
			page.Done = true
			return page, nil
		}
		page.Title = "Pay a thrift contribution"
		page.Intro = "Which contribution would you like to pay?"
		page.Fields = []webFlowField{{Name: "thrift_name", Label: "Contribution", Type: "select", Required: true, Options: opts}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	}
	if flow.Step == "checkout" || flow.Step == "done" {
		return a.wfCheckoutPage(r, flow), nil
	}
	contribution, err := a.wfThriftContribution(r, flow)
	if err != nil {
		page.Title = "No active contribution"
		page.Intro = err.Error() + ". Reopen from WhatsApp to try again."
		page.Done = true
		return page, nil
	}
	page.Title = "Pay thrift contribution"
	page.Review = []webFlowLine{
		{Term: "Group", Desc: contribution.GroupName},
		{Term: "Cycle", Desc: strconv.FormatInt(int64(contribution.CycleNumber), 10)},
		{Term: "Amount", Desc: domain.FormatNGN(contribution.AmountKobo)},
	}
	page.Fields = nil
	charge := contribution.AmountKobo + service.XegoCollectionFee(a.cfg, "card", contribution.AmountKobo).FeeKobo
	page.Actions = []webFlowAction{
		{Name: service.ProviderInterswitch, Label: "Pay " + domain.FormatNGN(charge) + " with card"},
		{Name: service.ProviderBankTransfer, Label: "Bank transfer"},
		{Name: service.ProviderWallet, Label: "Pay from wallet"},
		{Name: "back", Label: "Back"},
	}
	return page, nil
}

// wfThriftOnePage is the thrift-contribution flow's single-page fresh path:
// the group picker, the contribution summary once one is selected, and the
// payment rails together. A stored selection (reopened flows) prefills the
// select and its summary; the submit validates the choice before drafting.
func (a *App) wfThriftOnePage(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	opts, err := a.wfActiveContributionOptions(r, user)
	if err != nil {
		return page, err
	}
	if len(opts) == 0 {
		page.Title = "No active contributions"
		page.Intro = "You have no unpaid thrift contributions right now. When a group activates and your turn is due, Xego will let you know."
		page.Done = true
		return page, nil
	}
	page.Title = "Pay a thrift contribution"
	page.Intro = "Choose the contribution, confirm it below, then tap how you'd like to pay — nothing is charged until you tap a payment method."
	field := webFlowField{Name: "thrift_name", Label: "Contribution", Type: "select", Required: true, Options: opts}
	if name := flow.Payload["thrift_name"]; name != "" {
		field.Value = name
	}
	page.Fields = []webFlowField{field}
	page.Actions = a.wfMethodButtons(r, flow, true)
	if field.Value != "" {
		if contribution, err := a.wfThriftContribution(r, flow); err == nil {
			page.Review = []webFlowLine{
				{Term: "Group", Desc: contribution.GroupName},
				{Term: "Cycle", Desc: strconv.FormatInt(int64(contribution.CycleNumber), 10)},
				{Term: "Amount", Desc: domain.FormatNGN(contribution.AmountKobo)},
			}
		}
	}
	return page, nil
}

func (a *App) wfThriftContributeSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	if flow.Step == "checkout" || flow.Step == "done" {
		if action == "change_method" {
			a.wfChangeMethod(w, r, flow)
			return nil, nil
		}
		http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
		return nil, nil
	}
	if flow.Step == "" || flow.Step == "group" {
		if flow.Step == "" {
			// One-page fresh path: the tapped button is also the rail.
			method := action
			if !wfProviderValid(method, true) {
				return a.wfPageWithError(flow, page, "Choose a payment method."), nil
			}
			name := strings.TrimSpace(r.FormValue("thrift_name"))
			if name == "" {
				return a.wfPageWithError(flow, page, "Choose a contribution."), nil
			}
			payload := clonePayload(flow.Payload)
			payload["thrift_name"] = name
			if err := a.store.SaveWebFlowProgress(r.Context(), flow.Token, flow.Step, payload); err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			flow.Payload = payload
			contribution, err := a.wfThriftContribution(r, flow)
			if err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			merchant, err := a.store.ThriftSystemMerchant(r.Context())
			if err != nil {
				return a.wfPageWithError(flow, page, "Thrift payments are unavailable right now."), nil
			}
			payment, err := a.payments.CreateDraftForProvider(r.Context(), user, merchant, contribution.AmountKobo, method, flow.Channel, user.WhatsAppNumber)
			if err != nil {
				return a.wfAllowancePageError(flow, page, err), nil
			}
			if err := a.store.LinkThriftContributionPayment(r.Context(), contribution.ID, payment.ID); err != nil {
				return a.wfPageWithError(flow, page, "Could not link your contribution."), nil
			}
			if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
				return a.wfRoutePaymentFailed(r, flow, user, err)
			}
			return nil, nil
		}
		name := strings.TrimSpace(r.FormValue("thrift_name"))
		if name == "" {
			return a.wfPageWithError(flow, page, "Choose a contribution."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["thrift_name"] = name
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	}
	contribution, err := a.wfThriftContribution(r, flow)
	if err != nil {
		return a.wfPageWithError(flow, page, err.Error()), nil
	}
	if action == "back" {
		a.wfAdvance(w, r, flow, "group", flow.Payload)
		return nil, nil
	}
	method := action
	if !wfProviderValid(method, true) {
		return a.wfPageWithError(flow, page, "Choose a payment method."), nil
	}
	merchant, err := a.store.ThriftSystemMerchant(r.Context())
	if err != nil {
		return a.wfPageWithError(flow, page, "Thrift payments are unavailable right now."), nil
	}
	payment, err := a.payments.CreateDraftForProvider(r.Context(), user, merchant, contribution.AmountKobo, method, flow.Channel, user.WhatsAppNumber)
	if err != nil {
		return a.wfAllowancePageError(flow, page, err), nil
	}
	if err := a.store.LinkThriftContributionPayment(r.Context(), contribution.ID, payment.ID); err != nil {
		return a.wfPageWithError(flow, page, "Could not link your contribution."), nil
	}
	if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
		return a.wfRoutePaymentFailed(r, flow, user, err)
	}
	return nil, nil
}

// =========================================================================
// data/bills — Airtime/Data/Bills (Quickteller categories/billers/items)
// =========================================================================

func (a *App) wfDataStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	if flow.Step == "checkout" || flow.Step == "done" {
		return a.wfCheckoutPage(r, flow), nil
	}
	if a.bills == nil {
		page.Title = "Airtime/Data/Bills unavailable"
		page.Intro = "Bill payments are not configured right now."
		page.Done = true
		return page, nil
	}
	switch flow.Step {
	case "", "category", "product":
		cats, err := a.bills.ListCategories(r.Context())
		if err != nil {
			a.logger.WarnContext(r.Context(), "web flow list bill categories failed", "flow", flow.ID, "error", err)
			page.Title = "Airtime/Data/Bills"
			page.Intro = "We couldn't load categories right now. Please try again."
			page.Error = "Could not load categories right now."
			page.Actions = []webFlowAction{{Kind: "link", Label: "Try again", URL: "/w/" + flow.Token}}
			return page, nil
		}
		products := billProducts(cats)
		opts := make([]webFlowOption, 0, len(products))
		for _, product := range products {
			opts = append(opts, webFlowOption{
				Value: product.Key, Label: product.Label, Description: product.Description,
				Kind: product.Kind, Keywords: billCategoryKeywords(product.Label, product.Description, product.Kind),
			})
		}
		page.Title = "Airtime, data and bills"
		page.Intro = "Choose what you want to pay for."
		page.IsBillChooser = true
		page.BillChooserTitle = page.Title
		page.BillChooserPrompt = page.Intro
		page.BillChoiceField = "bill_category"
		page.BillCategories = opts
		if saved, err := a.store.ListSavedBills(r.Context(), user.ID, 5); err == nil {
			for _, bill := range saved {
				page.SavedBills = append(page.SavedBills, webFlowSavedBill{
					Action:       "pay_saved_bill:" + bill.ID.String(),
					BillerName:   firstNonEmpty(billBillerLabel(ports.BillBiller{ID: bill.BillerID, Name: bill.BillerName}), "Saved bill"),
					CustomerID:   maskSavedBillCustomerID(bill.CustomerID),
					CategoryName: bill.CategoryName,
					ItemName:     bill.ItemName,
					Kind:         billCategoryKind(firstNonEmpty(bill.CategoryName, bill.BillerName)),
				})
			}
		}
		return page, nil
	case "biller":
		categoryIDs := billCategoryIDs(flow.Payload["bill_category_ids"])
		if len(categoryIDs) == 0 {
			if legacyID, err := strconv.Atoi(flow.Payload["bill_category_id"]); err == nil && legacyID > 0 {
				categoryIDs = []int{legacyID}
			}
		}
		billersByID := make(map[int]ports.BillBiller)
		for _, categoryID := range categoryIDs {
			billers, err := a.bills.ListBillers(r.Context(), categoryID)
			if err != nil {
				a.logger.WarnContext(r.Context(), "web flow list bill billers failed", "flow", flow.ID, "category_id", categoryID, "error", err)
				page.Title = "Choose provider"
				page.Intro = "We couldn't load providers right now. Please try again."
				page.Error = "Could not load providers right now."
				page.Actions = []webFlowAction{{Kind: "link", Label: "Try again", URL: "/w/" + flow.Token}, {Name: "back", Label: "Back"}}
				return page, nil
			}
			for _, biller := range billers {
				if biller.CategoryID <= 0 {
					biller.CategoryID = categoryID
				}
				if _, exists := billersByID[biller.ID]; !exists {
					billersByID[biller.ID] = biller
				}
			}
		}
		billers := make([]ports.BillBiller, 0, len(billersByID))
		for _, biller := range billersByID {
			billers = append(billers, biller)
		}
		sort.SliceStable(billers, func(i, j int) bool {
			return strings.ToLower(billers[i].Name) < strings.ToLower(billers[j].Name)
		})
		opts := make([]webFlowOption, 0, len(billers))
		for _, biller := range billers {
			label := billBillerLabel(biller)
			value := strconv.Itoa(biller.ID) + ":" + strconv.Itoa(biller.CategoryID)
			opts = append(opts, webFlowOption{
				Value: value, Label: label, Description: cleanBillText(biller.ShortName),
				Kind:     billCategoryKind(biller.Name),
				Keywords: strings.ToLower(strings.Join([]string{label, biller.Name, biller.ShortName, biller.CustomerField1}, " ")),
			})
		}
		page.Title = "Choose a provider"
		page.Intro = "Choose a provider for " + firstNonEmpty(flow.Payload["bill_category_name"], "this product") + "."
		page.IsBillChooser = true
		page.BillChooserTitle = page.Title
		page.BillChooserPrompt = page.Intro
		page.BillChoiceField = "bill_biller"
		page.BillCategories = opts
		page.Actions = []webFlowAction{{Name: "back", Label: "Back to products"}}
		return page, nil
	case "validity":
		billerID, _ := strconv.Atoi(flow.Payload["bill_biller_id"])
		items, err := a.bills.ListItems(r.Context(), billerID)
		if err != nil {
			a.logger.WarnContext(r.Context(), "web flow list data validity groups failed", "flow", flow.ID, "biller_id", billerID, "error", err)
			page.Title = "Choose plan validity"
			page.Intro = "We couldn't load the available plans right now."
			page.Error = "Could not load plan validity periods."
			page.Actions = []webFlowAction{{Kind: "link", Label: "Try again", URL: "/w/" + flow.Token}, {Name: "back", Label: "Back to providers"}}
			return page, nil
		}
		page.Title = "Choose plan validity"
		page.Intro = "Choose how long the data plan should last."
		page.IsBillChooser = true
		page.BillChooserTitle = page.Title
		page.BillChooserPrompt = page.Intro
		page.BillChoiceField = "bill_validity_group"
		page.BillCategories = billValidityChoices(items)
		page.Actions = []webFlowAction{{Name: "back", Label: "Back to providers"}}
		return page, nil
	case "item":
		billerID, _ := strconv.Atoi(flow.Payload["bill_biller_id"])
		items, err := a.bills.ListItems(r.Context(), billerID)
		if err != nil {
			a.logger.WarnContext(r.Context(), "web flow list bill items failed", "flow", flow.ID, "biller_id", billerID, "error", err)
			page.Title = "Choose item"
			page.Intro = "We couldn't load items right now. Please try again."
			page.Error = "Could not load items right now."
			page.Actions = []webFlowAction{{Kind: "link", Label: "Try again", URL: "/w/" + flow.Token}, {Name: "back", Label: "Back"}}
			return page, nil
		}
		kind := flow.Payload["bill_product_kind"]
		opts := make([]webFlowOption, 0, len(items))
		for _, it := range items {
			if kind == "data" && isExcludedMobileDataItem(it.Name) {
				continue
			}
			if kind == "data" && flow.Payload["bill_validity_group"] != "" {
				group, _ := billValidity(it.Name)
				if group != flow.Payload["bill_validity_group"] {
					continue
				}
			}
			name := cleanBillItemName(it.Name)
			label := name
			description := ""
			if billItemIsFixed(kind, it) {
				label += " — " + domain.FormatNGN(roundBillPriceUpToNaira(it.AmountKobo))
			} else if it.AmountKobo > 0 {
				description = "Enter amount · suggested " + domain.FormatNGN(roundBillPriceUpToNaira(it.AmountKobo))
			} else {
				description = "Enter amount"
			}
			optionKind := kind
			if optionKind == "" {
				optionKind = billCategoryKind(name)
			}
			opts = append(opts, webFlowOption{
				Value: it.PaymentCode, Label: label, Description: description,
				Keywords: strings.ToLower(strings.Join([]string{name, it.Code, it.PaymentCode}, " ")),
				Kind:     optionKind,
			})
		}
		page.Title = "Choose item"
		page.Intro = "Choose an item/package for " + firstNonEmpty(flow.Payload["bill_biller_name"], "this provider") + "."
		page.IsBillChooser = true
		page.BillChooserTitle = page.Title
		page.BillChooserPrompt = page.Intro
		page.BillChoiceField = "bill_item"
		page.BillCategories = opts
		backLabel := "Back to providers"
		if kind == "data" {
			backLabel = "Back to validity"
		}
		page.Actions = []webFlowAction{{Name: "back", Label: backLabel}}
		return page, nil
	case "customer":
		page.Title = "Customer details"
		label := firstNonEmpty(flow.Payload["bill_customer_field"], "Customer ID / phone number")
		page.Intro = "Enter the details for " + firstNonEmpty(flow.Payload["bill_biller_name"], "this provider") + ". We’ll validate them before payment."
		fields := []webFlowField{{Name: "bill_customer_id", Label: label, Type: "text", Required: true, Value: flow.Payload["bill_customer_id"], Hint: "Use the exact account/phone/meter/smartcard number."}}
		if flow.Payload["bill_is_amount_fixed"] != "true" {
			fields = append(fields, webFlowField{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true, Value: wfKoboToNairaInput(wfInt(flow.Payload["bill_amount_kobo"])), Hint: "You can pay less or more than the due amount if the provider allows it."})
		}
		page.Fields = fields
		page.Actions = []webFlowAction{{Name: "next", Label: "Validate & continue"}, {Name: "back", Label: "Back to item"}}
		return page, nil
	case "review":
		amount := wfInt(flow.Payload["bill_amount_kobo"])
		surcharge := wfInt(flow.Payload["bill_surcharge_kobo"])
		total := amount + surcharge
		page.Title = "Confirm bill payment"
		page.Intro = "Confirm the customer details match the intended account. Nothing is charged until you choose a payment method."
		page.Review = []webFlowLine{
			{Term: "Category", Desc: flow.Payload["bill_category_name"]},
			{Term: "Provider", Desc: flow.Payload["bill_biller_name"]},
			{Term: "Item", Desc: flow.Payload["bill_item_name"]},
			{Term: "Customer ID", Desc: flow.Payload["bill_customer_id"]},
			{Term: "Customer name", Desc: firstNonEmpty(flow.Payload["bill_customer_name"], "(not returned)")},
			{Term: "Amount", Desc: domain.FormatNGN(roundBillPriceUpToNaira(amount))},
			{Term: "Service fee", Desc: domain.FormatNGN(roundBillPriceUpToNaira(surcharge))},
			{Term: "Total you pay", Desc: domain.FormatNGN(roundBillPriceUpToNaira(total))},
		}
		if strings.TrimSpace(flow.Payload["bill_customer_name"]) != "" {
			page.Review = append(page.Review, webFlowLine{Term: "Check", Desc: "Only continue if the customer name matches the intended account."})
		}
		page.Actions = a.wfMethodButtons(r, flow, true)
		page.Actions = append(page.Actions, webFlowAction{Name: "back", Label: "Back to details"})
		return page, nil
	}
	return page, fmt.Errorf("unknown data/bill step %q", flow.Step)
}

func (a *App) wfDataSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	if a.bills == nil {
		return a.wfPageWithError(flow, page, "Bill payments are not configured right now."), nil
	}
	switch flow.Step {
	case "", "category", "product":
		if strings.HasPrefix(action, "pay_saved_bill:") {
			savedBillID, err := uuid.Parse(strings.TrimPrefix(action, "pay_saved_bill:"))
			if err != nil {
				return a.wfPageWithError(flow, page, "That saved bill could not be opened."), nil
			}
			repayment, err := a.bills.PrepareSavedBillRepayment(r.Context(), user.ID, savedBillID, service.SavedBillRepaymentInput{})
			if err != nil {
				return a.wfPageWithError(flow, page, "That saved bill is no longer available: "+err.Error()), nil
			}
			payload := clonePayload(flow.Payload)
			payload["saved_bill_id"] = savedBillID.String()
			payload["bill_category_id"] = strconv.Itoa(repayment.Bill.CategoryID)
			payload["bill_category_name"] = firstNonEmpty(repayment.CategoryName, repayment.Bill.CategoryName)
			payload["bill_biller_id"] = strconv.Itoa(repayment.Bill.BillerID)
			payload["bill_biller_name"] = firstNonEmpty(billBillerLabel(ports.BillBiller{ID: repayment.Bill.BillerID, Name: firstNonEmpty(repayment.BillerName, repayment.Bill.BillerName)}), "Saved bill")
			payload["bill_payment_code"] = repayment.Bill.PaymentCode
			payload["bill_item_name"] = firstNonEmpty(repayment.ItemName, repayment.Bill.ItemName)
			payload["bill_item_code"] = repayment.Bill.ItemID
			payload["bill_is_amount_fixed"] = strconv.FormatBool(repayment.IsAmountFixed)
			payload["bill_surcharge_kobo"] = strconv.FormatInt(repayment.SurchargeKobo, 10)
			payload["bill_amount_kobo"] = strconv.FormatInt(repayment.AmountKobo, 10)
			payload["bill_customer_id"] = repayment.CustomerID
			payload["bill_customer_name"] = repayment.CustomerName
			payload["bill_customer_field"] = firstNonEmpty(flow.Payload["bill_customer_field"], "Customer ID / phone number")
			payload["bill_product_kind"] = billProductKind(firstNonEmpty(repayment.CategoryName, repayment.BillerName))
			payload["bill_customer_validated"] = "true"
			a.wfAdvance(w, r, flow, "customer", payload)
			return nil, nil
		}
		productKey := strings.TrimSpace(r.FormValue("bill_category"))
		if productKey == "" {
			return a.wfPageWithError(flow, page, "Choose a category."), nil
		}
		cats, err := a.bills.ListCategories(r.Context())
		if err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		product, found := billProductByKey(cats, productKey)
		if !found {
			// Existing open flows submitted a numeric category ID. Keep those
			// links usable while new flows use the product keys above.
			if legacyID, parseErr := strconv.Atoi(productKey); parseErr == nil {
				productKey = "category:" + strconv.Itoa(legacyID)
				product, found = billProductByKey(cats, productKey)
			}
		}
		if !found {
			return a.wfPageWithError(flow, page, "Selected category was not found."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["bill_category_id"] = strconv.Itoa(product.CategoryIDs[0])
		payload["bill_category_ids"] = billCategoryIDsString(product.CategoryIDs)
		payload["bill_category_name"] = product.Label
		payload["bill_product_kind"] = product.Kind
		// reset downstream
		for _, k := range []string{"bill_biller_id", "bill_biller_category_id", "bill_biller_name", "bill_payment_code", "bill_item_name", "bill_item_code", "bill_validity_group", "bill_customer_id", "bill_customer_name", "bill_customer_validated", "bill_amount_kobo", "bill_surcharge_kobo", "bill_is_amount_fixed", "bill_customer_field", "saved_bill_id"} {
			delete(payload, k)
		}
		a.wfAdvance(w, r, flow, "biller", payload)
		return nil, nil
	case "biller":
		if action == "back" {
			a.wfAdvance(w, r, flow, "product", flow.Payload)
			return nil, nil
		}
		selection := strings.Split(strings.TrimSpace(r.FormValue("bill_biller")), ":")
		billerID, _ := strconv.Atoi(selection[0])
		if billerID <= 0 {
			return a.wfPageWithError(flow, page, "Choose a provider."), nil
		}
		categoryID, _ := strconv.Atoi(flow.Payload["bill_category_id"])
		if len(selection) > 1 {
			if selectedCategoryID, parseErr := strconv.Atoi(selection[1]); parseErr == nil && selectedCategoryID > 0 {
				categoryID = selectedCategoryID
			}
		}
		var picked *ports.BillBiller
		for _, candidateCategoryID := range billCategoryIDs(flow.Payload["bill_category_ids"]) {
			billers, listErr := a.bills.ListBillers(r.Context(), candidateCategoryID)
			if listErr != nil {
				return a.wfPageWithError(flow, page, listErr.Error()), nil
			}
			for i := range billers {
				if billers[i].ID == billerID && (categoryID == candidateCategoryID || categoryID == billers[i].CategoryID) {
					picked = &billers[i]
					if picked.CategoryID <= 0 {
						picked.CategoryID = candidateCategoryID
					}
					categoryID = picked.CategoryID
					break
				}
			}
			if picked != nil {
				break
			}
		}
		// Legacy flows can contain only the original category ID.
		if picked == nil && len(billCategoryIDs(flow.Payload["bill_category_ids"])) == 0 {
			billers, listErr := a.bills.ListBillers(r.Context(), categoryID)
			if listErr != nil {
				return a.wfPageWithError(flow, page, listErr.Error()), nil
			}
			for i := range billers {
				if billers[i].ID == billerID {
					picked = &billers[i]
					if picked.CategoryID <= 0 {
						picked.CategoryID = categoryID
					}
					break
				}
			}
		}
		if picked == nil {
			return a.wfPageWithError(flow, page, "Selected provider was not found."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["bill_biller_id"] = strconv.Itoa(billerID)
		payload["bill_biller_category_id"] = strconv.Itoa(picked.CategoryID)
		payload["bill_biller_name"] = billBillerLabel(*picked)
		payload["bill_customer_field"] = firstNonEmpty(strings.TrimSpace(picked.CustomerField1), "Customer ID / phone number")
		for _, k := range []string{"bill_payment_code", "bill_item_name", "bill_item_code", "bill_customer_id", "bill_customer_name", "bill_customer_validated", "bill_amount_kobo", "bill_surcharge_kobo", "bill_is_amount_fixed", "bill_validity_group", "saved_bill_id"} {
			delete(payload, k)
		}
		if picked.CategoryName != "" {
			payload["bill_category_name"] = firstNonEmpty(flow.Payload["bill_category_name"], picked.CategoryName)
		}
		nextStep := "item"
		if payload["bill_product_kind"] == "data" {
			nextStep = "validity"
		}
		a.wfAdvance(w, r, flow, nextStep, payload)
		return nil, nil
	case "validity":
		if action == "back" {
			a.wfAdvance(w, r, flow, "biller", flow.Payload)
			return nil, nil
		}
		group := strings.TrimSpace(r.FormValue("bill_validity_group"))
		billerID, _ := strconv.Atoi(flow.Payload["bill_biller_id"])
		items, err := a.bills.ListItems(r.Context(), billerID)
		if err != nil {
			return a.wfPageWithError(flow, page, "We couldn't reload these plans. Go back and choose the provider again."), nil
		}
		validGroup := false
		for _, choice := range billValidityChoices(items) {
			if choice.Value == group {
				validGroup = true
				break
			}
		}
		if !validGroup {
			return a.wfPageWithError(flow, page, "Choose a plan validity period."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["bill_validity_group"] = group
		for _, key := range []string{"bill_payment_code", "bill_item_name", "bill_item_code", "bill_customer_id", "bill_customer_name", "bill_customer_validated", "bill_amount_kobo", "bill_surcharge_kobo", "bill_is_amount_fixed", "saved_bill_id"} {
			delete(payload, key)
		}
		a.wfAdvance(w, r, flow, "item", payload)
		return nil, nil
	case "item":
		if action == "back" {
			nextStep := "biller"
			if flow.Payload["bill_product_kind"] == "data" && flow.Payload["bill_validity_group"] != "" {
				nextStep = "validity"
			}
			a.wfAdvance(w, r, flow, nextStep, flow.Payload)
			return nil, nil
		}
		paymentCode := strings.TrimSpace(r.FormValue("bill_item"))
		if paymentCode == "" {
			return a.wfPageWithError(flow, page, "Choose an item."), nil
		}
		billerID, _ := strconv.Atoi(flow.Payload["bill_biller_id"])
		items, err := a.bills.ListItems(r.Context(), billerID)
		if err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		var picked *ports.BillItem
		for i := range items {
			if flow.Payload["bill_product_kind"] == "data" && isExcludedMobileDataItem(items[i].Name) {
				continue
			}
			if flow.Payload["bill_product_kind"] == "data" && flow.Payload["bill_validity_group"] != "" {
				group, _ := billValidity(items[i].Name)
				if group != flow.Payload["bill_validity_group"] {
					continue
				}
			}
			if strings.TrimSpace(items[i].PaymentCode) == paymentCode {
				picked = &items[i]
				break
			}
		}
		if picked == nil {
			return a.wfPageWithError(flow, page, "Selected item was not found."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["bill_payment_code"] = picked.PaymentCode
		payload["bill_item_name"] = cleanBillItemName(picked.Name)
		payload["bill_item_code"] = picked.Code
		fixed := billItemIsFixed(payload["bill_product_kind"], *picked)
		payload["bill_is_amount_fixed"] = strconv.FormatBool(fixed)
		payload["bill_surcharge_kobo"] = strconv.FormatInt(picked.SurchargeKobo, 10)
		if fixed {
			payload["bill_amount_kobo"] = strconv.FormatInt(picked.AmountKobo, 10)
		} else {
			if picked.AmountKobo > 0 {
				payload["bill_amount_kobo"] = strconv.FormatInt(picked.AmountKobo, 10)
			} else {
				delete(payload, "bill_amount_kobo")
			}
		}
		for _, key := range []string{"bill_customer_id", "bill_customer_name", "bill_customer_validated", "saved_bill_id"} {
			delete(payload, key)
		}
		a.wfAdvance(w, r, flow, "customer", payload)
		return nil, nil
	case "customer":
		if action == "back" {
			a.wfAdvance(w, r, flow, "item", flow.Payload)
			return nil, nil
		}
		customerID := strings.TrimSpace(r.FormValue("bill_customer_id"))
		amount := wfInt(flow.Payload["bill_amount_kobo"])
		savedBillID := strings.TrimSpace(flow.Payload["saved_bill_id"])
		if savedBillID != "" {
			id, err := uuid.Parse(savedBillID)
			if err != nil {
				return a.wfPageWithError(flow, page, "That saved bill could not be opened."), nil
			}
			// Ignore any customer ID or amount typed into the form: the saved
			// record's customer and the provider's live item always win.
			if flow.Payload["bill_is_amount_fixed"] != "true" {
				parsed, err := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("amount_kobo")), a.cfg.PaymentMinKobo, a.cfg.PaymentMaxKobo)
				if err == nil && parsed > 0 {
					amount = parsed
				}
			}
			repayment, err := a.bills.PrepareSavedBillRepayment(r.Context(), user.ID, id, service.SavedBillRepaymentInput{AmountKobo: amount})
			if err != nil {
				return a.wfPageWithError(flow, page, "Customer validation failed. Check the details and try again."), nil
			}
			customerID = repayment.CustomerID
			amount = repayment.AmountKobo
			payload := clonePayload(flow.Payload)
			payload["bill_customer_id"] = customerID
			payload["bill_customer_name"] = repayment.CustomerName
			payload["bill_customer_validated"] = "true"
			payload["bill_amount_kobo"] = strconv.FormatInt(amount, 10)
			payload["bill_surcharge_kobo"] = strconv.FormatInt(repayment.SurchargeKobo, 10)
			a.wfAdvance(w, r, flow, "review", payload)
			return nil, nil
		}
		if customerID == "" {
			return a.wfPageWithError(flow, page, "Enter the customer ID."), nil
		}
		if flow.Payload["bill_is_amount_fixed"] != "true" {
			parsed, err := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("amount_kobo")), a.cfg.PaymentMinKobo, a.cfg.PaymentMaxKobo)
			if err != nil {
				return a.wfPageWithError(flow, page, "Enter a valid amount."), nil
			}
			amount = parsed
		}
		if amount <= 0 {
			return a.wfPageWithError(flow, page, "Enter a valid amount."), nil
		}
		// Mandatory customer validation before payment.
		validation, err := a.bills.ValidateCustomer(r.Context(), flow.Payload["bill_payment_code"], customerID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Customer validation failed. Check the details and try again."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["bill_customer_id"] = firstNonEmpty(validation.CustomerID, customerID)
		payload["bill_customer_validated"] = "true"
		if strings.TrimSpace(validation.CustomerName) != "" {
			payload["bill_customer_name"] = validation.CustomerName
		} else {
			delete(payload, "bill_customer_name")
		}
		payload["bill_amount_kobo"] = strconv.FormatInt(amount, 10)
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action == "back" {
			a.wfAdvance(w, r, flow, "customer", flow.Payload)
			return nil, nil
		}
		method := action
		if !wfProviderValid(method, true) {
			return a.wfPageWithError(flow, page, "Choose a payment method."), nil
		}
		amount := wfInt(flow.Payload["bill_amount_kobo"])
		surcharge := wfInt(flow.Payload["bill_surcharge_kobo"])
		total := amount + surcharge
		savedBillID := strings.TrimSpace(flow.Payload["saved_bill_id"])
		if savedBillID != "" {
			id, err := uuid.Parse(savedBillID)
			if err == nil {
				repayment, err := a.bills.PrepareSavedBillRepayment(r.Context(), user.ID, id, service.SavedBillRepaymentInput{AmountKobo: amount})
				if err != nil {
					return a.wfPageWithError(flow, page, "This saved bill could not be revalidated: "+err.Error()), nil
				}
				if repayment.AmountKobo != amount || repayment.SurchargeKobo != surcharge || repayment.CustomerID != flow.Payload["bill_customer_id"] || repayment.CustomerName != flow.Payload["bill_customer_name"] {
					payload := clonePayload(flow.Payload)
					payload["bill_amount_kobo"] = strconv.FormatInt(repayment.AmountKobo, 10)
					payload["bill_surcharge_kobo"] = strconv.FormatInt(repayment.SurchargeKobo, 10)
					payload["bill_customer_id"] = repayment.CustomerID
					payload["bill_customer_name"] = repayment.CustomerName
					a.wfAdvance(w, r, flow, "review", payload)
					http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
					return nil, nil
				}
				amount = repayment.AmountKobo
				surcharge = repayment.SurchargeKobo
				total = amount + surcharge
			}
		}
		if !strings.EqualFold(flow.Payload["bill_customer_validated"], "true") {
			return a.wfPageWithError(flow, page, "Validate the customer details before continuing."), nil
		}
		billerID, _ := strconv.Atoi(flow.Payload["bill_biller_id"])
		currentItems, err := a.bills.ListItems(r.Context(), billerID)
		if err != nil {
			return a.wfPageWithError(flow, page, "We couldn't confirm the current item price. Try again before paying."), nil
		}
		var currentItem *ports.BillItem
		for i := range currentItems {
			if currentItems[i].PaymentCode == flow.Payload["bill_payment_code"] {
				currentItem = &currentItems[i]
				break
			}
		}
		if currentItem == nil {
			return a.wfPageWithError(flow, page, "This item is no longer available. Go back and choose another."), nil
		}
		currentFixed := billItemIsFixed(flow.Payload["bill_product_kind"], *currentItem)
		currentAmount := wfInt(flow.Payload["bill_amount_kobo"])
		priceChanged := currentFixed && currentItem.AmountKobo != currentAmount
		fixedStateChanged := currentFixed != (flow.Payload["bill_is_amount_fixed"] == "true")
		surchargeChanged := currentItem.SurchargeKobo != surcharge
		nameChanged := cleanBillItemName(currentItem.Name) != flow.Payload["bill_item_name"]
		if priceChanged || fixedStateChanged || surchargeChanged || nameChanged {
			payload := clonePayload(flow.Payload)
			payload["bill_item_name"] = cleanBillItemName(currentItem.Name)
			payload["bill_is_amount_fixed"] = strconv.FormatBool(currentFixed)
			payload["bill_surcharge_kobo"] = strconv.FormatInt(currentItem.SurchargeKobo, 10)
			if currentFixed {
				payload["bill_amount_kobo"] = strconv.FormatInt(currentItem.AmountKobo, 10)
			} else if fixedStateChanged {
				delete(payload, "bill_amount_kobo")
				delete(payload, "bill_customer_validated")
			}
			nextStep := flow.Step
			if fixedStateChanged && !currentFixed {
				nextStep = "customer"
			}
			if err := a.store.SaveWebFlowProgress(r.Context(), flow.Token, nextStep, payload); err != nil {
				return a.wfPageWithError(flow, page, "We couldn't refresh the current item details. Try again."), nil
			}
			flow.Payload = payload
			flow.Step = nextStep
			updatedPage, renderErr := a.wfDataStep(r, flow, user)
			if renderErr != nil {
				return nil, renderErr
			}
			updatedPage.Error = "The provider item details changed. Check the updated details before continuing."
			return &updatedPage, nil
		}
		if amount <= 0 || total <= 0 {
			return a.wfPageWithError(flow, page, "Amount is missing. Go back and try again."), nil
		}
		catID, _ := strconv.Atoi(flow.Payload["bill_category_id"])
		if billerCategoryID, parseErr := strconv.Atoi(flow.Payload["bill_biller_category_id"]); parseErr == nil && billerCategoryID > 0 {
			catID = billerCategoryID
		}
		recipient := billPaymentRecipient(flow)
		order, err := a.bills.CreateOrder(r.Context(), user, flow.Channel, recipient, store.BillOrderView{
			CategoryID: catID, CategoryName: flow.Payload["bill_category_name"],
			BillerID: billerID, BillerName: flow.Payload["bill_biller_name"],
			ItemID: flow.Payload["bill_item_code"], ItemName: flow.Payload["bill_item_name"],
			PaymentCode: flow.Payload["bill_payment_code"],
			CustomerID:  flow.Payload["bill_customer_id"], CustomerName: flow.Payload["bill_customer_name"],
			AmountKobo: amount, SurchargeKobo: surcharge, TotalKobo: total,
			Currency: "NGN", IsAmountFixed: flow.Payload["bill_is_amount_fixed"] == "true",
		}, flow.Payload["bill_customer_id"])
		if err != nil {
			return a.wfPageWithError(flow, page, "The bill order could not be created: "+err.Error()), nil
		}
		payment, _, err := a.bills.CreatePaymentForOrder(r.Context(), user, order, method, flow.Channel, recipient)
		if err != nil {
			return a.wfAllowancePageError(flow, page, err), nil
		}
		if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
			return a.wfRoutePaymentFailed(r, flow, user, err)
		}
		return nil, nil
	case "checkout", "done":
		if action == "change_method" {
			a.wfChangeMethod(w, r, flow)
			return nil, nil
		}
		http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
		return nil, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

func billPaymentRecipient(flow store.WebFlow) string {
	return strings.TrimSpace(flow.Payload["bill_customer_id"])
}

// billCategoryKind maps a provider category name to the small set of icon
// kinds the Airtime/Data/Bills chooser renders. Unknown categories fall back
// to the generic "other" icon.
func billCategoryKind(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(n, "data"):
		return "data"
	case strings.Contains(n, "airtime"), strings.Contains(n, "air time"),
		strings.Contains(n, "mobile recharge"), strings.Contains(n, "recharge"):
		return "airtime"
	case strings.Contains(n, "electric"):
		return "electricity"
	case strings.Contains(n, "cable"), strings.Contains(n, "tv"):
		return "cable"
	case strings.Contains(n, "internet"), strings.Contains(n, "broadband"), strings.Contains(n, "wifi"):
		return "internet"
	case strings.Contains(n, "education"), strings.Contains(n, "school"):
		return "education"
	case strings.Contains(n, "govt"), strings.Contains(n, "government"), strings.Contains(n, "tax"):
		return "govt"
	default:
		return "other"
	}
}

// billCategoryKeywords enriches a category's own name/description with the
// everyday terms customers search for (network names, prepaid/postpaid, etc.).
func billCategoryKeywords(name, description, kind string) string {
	extra := map[string]string{
		"airtime":     "top-up topup recharge mtn airtel glo 9mobile t2",
		"data":        "bundles internet mobile mtn airtel glo 9mobile t2",
		"electricity": "power prepaid postpaid ekedc ikedc",
		"cable":       "dstv gotv startimes showmax",
		"internet":    "broadband fiber fibre spectranet smile starlink",
		"education":   "school fees waec jamb",
		"govt":        "taxes government levy remita",
		"other":       "utilities",
	}
	return strings.ToLower(strings.TrimSpace(strings.Join([]string{name, description, extra[kind]}, " ")))
}

// maskSavedBillCustomerID keeps the identifier recognizable without
// displaying its full value in the saved-bill list.
func maskSavedBillCustomerID(customerID string) string {
	runes := []rune(strings.TrimSpace(customerID))
	if len(runes) <= 4 {
		if len(runes) <= 2 {
			return strings.Repeat("•", len(runes))
		}
		return strings.Repeat("•", len(runes)-2) + string(runes[len(runes)-2:])
	}
	if len(runes) <= 8 {
		return strings.Repeat("•", len(runes)-4) + string(runes[len(runes)-4:])
	}
	return string(runes[:4]) + strings.Repeat("•", len(runes)-8) + string(runes[len(runes)-4:])
}

// =========================================================================
// topup — fund the Xego wallet
// =========================================================================

func (a *App) wfTopupStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	if a.cfg.InterswitchWalletsEnabled {
		page.Title = "Fund your Xego wallet"
		account, err := a.store.StandingAccountByUser(r.Context(), user.ID)
		if err != nil || strings.TrimSpace(account.AccountNumber) == "" || account.ProvisioningStatus != "provisioned" {
			page.Intro = "Your Interswitch wallet and linked account are still being provisioned. You’ll receive an account number to fund as soon as setup is complete."
			return page, nil
		}
		bank := strings.TrimSpace(account.BankName)
		if bank == "" {
			bank = "Interswitch"
		}
		name := strings.TrimSpace(account.AccountName)
		if name == "" {
			name = strings.TrimSpace(user.DisplayName)
		}
		page.Intro = "Send money to this linked account. Your wallet balance updates after Interswitch confirms the transfer."
		page.Review = []webFlowLine{
			{Term: "Account name", Desc: name},
			{Term: "Account number", Desc: account.AccountNumber},
			{Term: "Bank", Desc: bank},
		}
		page.Actions = []webFlowAction{{Name: "close", Label: "Done"}}
		return page, nil
	}
	switch flow.Step {
	case "", "amount":
		if flow.Step == "" {
			return a.wfTopupOnePage(r, flow), nil
		}
		page.Title = "Top up your wallet"
		page.Intro = fmt.Sprintf("How much would you like to add? Between %s and %s.", domain.FormatNGN(a.cfg.PaymentMinKobo), domain.FormatNGN(a.cfg.PaymentMaxKobo))
		page.Fields = []webFlowField{{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "review":
		page.Title = "Review wallet top-up"
		page.Review = []webFlowLine{{Term: "Amount to add", Desc: domain.FormatNGN(wfInt(flow.Payload["amount_kobo"]))}}
		page.Fields = nil
		charge := wfInt(flow.Payload["amount_kobo"]) + service.XegoCollectionFee(a.cfg, "card", wfInt(flow.Payload["amount_kobo"])).FeeKobo
		page.Actions = []webFlowAction{
			{Name: service.ProviderInterswitch, Label: "Pay " + domain.FormatNGN(charge) + " with card"},
			{Name: service.ProviderBankTransfer, Label: "Bank transfer"},
			{Name: "back", Label: "Back"},
		}
		return page, nil
	case "checkout", "done":
		return a.wfCheckoutPage(r, flow), nil
	}
	return page, fmt.Errorf("unknown topup step %q", flow.Step)
}

// wfTopupOnePage is the top-up flow's single-page fresh path: the amount
// field and the payment rails together. Nothing is charged until a method
// button is tapped — the submit validates the amount first.
func (a *App) wfTopupOnePage(r *http.Request, flow store.WebFlow) webFlowPage {
	page := a.wfPage(flow)
	page.Title = "Top up your wallet"
	page.Intro = fmt.Sprintf("How much would you like to add? Between %s and %s. Choose how to pay below — nothing is charged until you tap a payment method.", domain.FormatNGN(a.cfg.PaymentMinKobo), domain.FormatNGN(a.cfg.PaymentMaxKobo))
	field := webFlowField{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true}
	if amount := wfInt(flow.Payload["amount_kobo"]); amount > 0 {
		field.Value = wfKoboToNairaInput(amount)
	}
	page.Fields = []webFlowField{field}
	page.Actions = a.wfMethodButtons(r, flow, false)
	return page
}

func (a *App) wfTopupSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	if a.cfg.InterswitchWalletsEnabled {
		_, _, _ = a.store.CompleteWebFlow(r.Context(), flow.Token)
		http.Redirect(w, r, "/w/"+flow.Token+"/complete", http.StatusSeeOther)
		return nil, nil
	}
	switch flow.Step {
	case "", "amount":
		amount, err := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("amount_kobo")), a.cfg.PaymentMinKobo, a.cfg.PaymentMaxKobo)
		if err != nil {
			return a.wfPageWithError(flow, page, "Enter a valid amount between "+domain.FormatNGN(a.cfg.PaymentMinKobo)+" and "+domain.FormatNGN(a.cfg.PaymentMaxKobo)+"."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["amount_kobo"] = strconv.FormatInt(amount, 10)
		if flow.Step == "" {
			// One-page fresh path: the tapped button is also the rail.
			method := action
			if !wfProviderValid(method, false) {
				return a.wfPageWithError(flow, page, "Choose a payment method."), nil
			}
			payment, err := a.payments.CreateWalletTopupDraft(r.Context(), user, flow.Channel, user.WhatsAppNumber, amount, method)
			if err != nil {
				return a.wfAllowancePageError(flow, page, err), nil
			}
			if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
				return a.wfRoutePaymentFailed(r, flow, user, err)
			}
			return nil, nil
		}
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action == "back" {
			a.wfAdvance(w, r, flow, "amount", flow.Payload)
			return nil, nil
		}
		method := action
		if !wfProviderValid(method, false) {
			return a.wfPageWithError(flow, page, "Choose a payment method."), nil
		}
		amount := wfInt(flow.Payload["amount_kobo"])
		payment, err := a.payments.CreateWalletTopupDraft(r.Context(), user, flow.Channel, user.WhatsAppNumber, amount, method)
		if err != nil {
			return a.wfAllowancePageError(flow, page, err), nil
		}
		if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
			return a.wfRoutePaymentFailed(r, flow, user, err)
		}
		return nil, nil
	case "checkout", "done":
		if action == "change_method" {
			a.wfChangeMethod(w, r, flow)
			return nil, nil
		}
		http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
		return nil, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

// =========================================================================
// individual_pay — send money to a recipient's bank account
// =========================================================================

func (a *App) wfIndividualPayStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "phone":
		// Two-page shape: recipient (phone + amount + bank) here, then the
		// account number, summary, and payment rails on the review page. The
		// AI ask-bar/upload/voice capture fields let a typed, photographed,
		// or dictated instruction prefill the three fields below.
		page.Title = "Send money to an individual"
		page.Intro = "Who are you paying, and how much? The recipient receives the amount less the NIP fee — nothing is charged until you tap a payment method on the next page."
		phoneField := webFlowField{Name: "recipient_phone", Label: "Recipient phone", Type: "tel", Required: true, Hint: "e.g. 08012345678", Value: flow.Payload["recipient_phone"]}
		amountField := webFlowField{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true, Value: wfKoboToNairaInput(wfInt(flow.Payload["amount_kobo"]))}
		amountField.Hint = "e.g. 5000"
		if flow.Payload["amount_kobo"] == "" {
			if read := wfBillAmountKobo(wfIndividualCapturedText(flow.Payload)); read >= a.cfg.PaymentMinKobo && read <= a.cfg.PaymentMaxKobo {
				amountField.Value = wfKoboToNairaInput(read)
				amountField.Hint = "Read from your instruction — confirm or edit before continuing."
			}
		}
		bankField := webFlowField{Name: "bank_code", Label: "Recipient's bank", Type: "text", Required: true, Hint: "e.g. GTBank or 058", Value: flow.Payload["bank_code"]}
		page.Fields = append([]webFlowField{wfIndividualAskField(flow.Payload), phoneField, amountField, bankField}, wfIndividualCaptureFields()...)
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "amount":
		page.Title = "Amount to send"
		page.Intro = fmt.Sprintf("Between %s and %s. The recipient receives this less the NIP fee.", domain.FormatNGN(a.cfg.PaymentMinKobo), domain.FormatNGN(a.cfg.PaymentMaxKobo))
		page.Fields = []webFlowField{{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "bank":
		page.Title = "Recipient's bank"
		page.Intro = "Type the recipient's bank name (e.g. Access, GTBank, Zenith) or bank code (e.g. 044)."
		page.Fields = []webFlowField{{Name: "bank_code", Label: "Bank name or code", Type: "text", Required: true, Hint: "e.g. GTBank or 058"}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "bank_pick":
		query := flow.Payload["bank_query"]
		opts, err := a.wfBankOptions(r, query)
		if err != nil {
			return page, err
		}
		page.Title = "Recipient's bank"
		if len(opts) == 0 {
			page.Intro = "No banks matched that search. Go back and type the bank name again."
			page.Actions = []webFlowAction{{Name: "back", Label: "Back"}}
			return page, nil
		}
		page.Intro = "That name matched several banks. Choose the one you mean."
		page.Fields = []webFlowField{{Name: "bank_pick", Label: "Bank", Type: "select", Required: true, Options: opts}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "account":
		page.Title = "Recipient's account"
		page.Intro = "Enter the recipient's 10-digit bank account number."
		page.Fields = []webFlowField{{Name: "account_number", Label: "Account number", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "review":
		amount := wfInt(flow.Payload["amount_kobo"])
		collectionFee := service.XegoCollectionFee(a.cfg, "transfer", amount)
		nipFee := service.XegoPayoutFee(a.cfg, amount)
		page.Title = "Review your transfer"
		page.Review = []webFlowLine{
			{Term: "Recipient", Desc: flow.Payload["recipient_phone"]},
			{Term: "Bank", Desc: wfBankLabel(flow.Payload)},
			{Term: "Amount", Desc: domain.FormatNGN(amount)},
			{Term: "Collection fee", Desc: domain.FormatNGN(collectionFee.FeeKobo)},
			{Term: "Total you pay", Desc: domain.FormatNGN(amount + collectionFee.FeeKobo)},
			{Term: "Recipient receives", Desc: domain.FormatNGN(amount-nipFee) + " (after NIP fee)"},
		}
		page.Fields = []webFlowField{{Name: "account_number", Label: "Recipient's account number", Type: "text", Required: true, Hint: "10 digits", Value: flow.Payload["account_number"]}}
		page.Actions = append(a.wfMethodButtons(r, flow, true), webFlowAction{Name: "back", Label: "Back"})
		return page, nil
	case "checkout", "done":
		return a.wfCheckoutPage(r, flow), nil
	}
	return page, fmt.Errorf("unknown individual_pay step %q", flow.Step)
}

func (a *App) wfIndividualPaySubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "phone":
		// Two-page fresh path: validate phone, amount, and bank together, then
		// advance to review (account number + rails). Bank resolution keeps
		// the legacy ambiguous-name picker for a multi-match query. A captured
		// instruction (ask-bar / photo / voice) is parsed first so whatever the
		// customer typed directly still wins, while parsed fields fill in the
		// blanks — including the account number, prefilled on review.
		payload := clonePayload(flow.Payload)
		a.wfIndividualPrefill(r, flow, payload)

		phoneRaw := strings.TrimSpace(r.FormValue("recipient_phone"))
		if phoneRaw == "" {
			phoneRaw = strings.TrimSpace(payload["recipient_phone"])
		}
		phone := domain.CanonicalE164Phone(phoneRaw)
		if len(strings.TrimPrefix(phone, "+")) < 10 {
			return a.wfPageWithError(flow, page, "That doesn't look like a valid phone number. Try again (e.g. 08012345678)."), nil
		}
		if phone == user.WhatsAppNumber {
			return a.wfPageWithError(flow, page, "You cannot send money to yourself."), nil
		}
		amountRaw := strings.TrimSpace(r.FormValue("amount_kobo"))
		if amountRaw == "" {
			amountRaw = wfKoboToNairaInput(wfInt(payload["amount_kobo"]))
		}
		amount, err := domain.ParseNGNAmount(amountRaw, a.cfg.PaymentMinKobo, a.cfg.PaymentMaxKobo)
		if err != nil {
			return a.wfPageWithError(flow, page, "Enter a valid amount in naira."), nil
		}
		raw := strings.TrimSpace(r.FormValue("bank_code"))
		if raw == "" {
			raw = strings.TrimSpace(payload["bank_code"])
		}
		resolution, rerr := service.ResolveBank(r.Context(), a.store, raw)
		payload["recipient_phone"] = phone
		payload["amount_kobo"] = strconv.FormatInt(amount, 10)
		if errors.Is(rerr, service.ErrBankAmbiguous) {
			payload["bank_query"] = raw
			a.wfAdvance(w, r, flow, "bank_pick", payload)
			return nil, nil
		}
		if errors.Is(rerr, service.ErrBankNotFound) {
			return a.wfPageWithError(flow, page, "We couldn't find that bank. Type the bank name (e.g. Access, GTBank, Zenith) or code (e.g. 044)."), nil
		}
		if rerr != nil {
			return a.wfPageWithError(flow, page, "Could not resolve the bank. Try again."), nil
		}
		payload["bank_code"] = resolution.Code
		payload["bank_name"] = resolution.Name
		delete(payload, "bank_query")
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "amount", "bank", "account":
		// In-flight flows minted before the two-page cut: carry the entered
		// value forward and land on review, which completes the flow.
		payload := clonePayload(flow.Payload)
		switch flow.Step {
		case "amount":
			if v, err := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("amount_kobo")), a.cfg.PaymentMinKobo, a.cfg.PaymentMaxKobo); err == nil {
				payload["amount_kobo"] = strconv.FormatInt(v, 10)
			}
		case "bank":
			if v := strings.TrimSpace(r.FormValue("bank_code")); v != "" {
				payload["bank_code"] = v
			}
		case "account":
			if v := strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(r.FormValue("account_number"))); len(v) == 10 && digitsOnly(v) {
				payload["account_number"] = v
			}
		}
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "bank_pick":
		code := strings.TrimSpace(r.FormValue("bank_pick"))
		bank, err := a.store.BankByCode(r.Context(), code)
		if errors.Is(err, store.ErrBankNotFound) {
			return a.wfPageWithError(flow, page, "That bank is no longer available. Go back and choose again."), nil
		}
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not resolve the bank. Try again."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["bank_code"] = bank.Code
		payload["bank_name"] = bank.Name
		delete(payload, "bank_query")
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action == "back" {
			a.wfAdvance(w, r, flow, "phone", flow.Payload)
			return nil, nil
		}
		// The account number is the review page's one field: validate it here
		// so the customer lands back on this page with their entry kept.
		account := strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(r.FormValue("account_number")))
		if len(account) != 10 || !digitsOnly(account) {
			return a.wfPageWithError(flow, page, "Account number must be exactly 10 digits."), nil
		}
		// Payment options are link buttons; the tapped button's name is the method.
		method := action
		if !wfProviderValid(method, true) {
			return a.wfPageWithError(flow, page, "Choose a payment method."), nil
		}
		amount := wfInt(flow.Payload["amount_kobo"])
		collectionFee := service.XegoCollectionFee(a.cfg, "transfer", amount)
		nipFee := service.XegoPayoutFee(a.cfg, amount)
		totalPay := amount + collectionFee.FeeKobo
		recipientGets := amount - nipFee
		recipientPhone := flow.Payload["recipient_phone"]
		bankCode := flow.Payload["bank_code"]
		bankName := flow.Payload["bank_name"]
		accountNumber := account
		// Resolve the recipient user + destination so the post-success hook
		// can settle without any session state, exactly like the chat flow.
		recipientUser, err := a.store.GetOrCreateUser(r.Context(), recipientPhone)
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not resolve the recipient. Please go back and try again."), nil
		}
		if err := a.store.SaveWebFlowProgress(r.Context(), flow.Token, flow.Step, payloadWith(flow.Payload, "account_number", accountNumber)); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		if _, err := a.store.GetOrCreateUserPayoutDestination(r.Context(), recipientUser.ID, bankCode, bankName, accountNumber, ""); err != nil {
			return a.wfPageWithError(flow, page, "Could not save the recipient's bank details."), nil
		}
		// The draft carries the rail the customer actually chose: wallet pays
		// inline (wfRoutePayment), card/transfer initialize the hosted
		// gateway, whose provider gate (hostedCheckoutPay) must match.
		payment, err := a.payments.CreateIndividualPayDraftWithProvider(r.Context(), user, flow.Channel, user.WhatsAppNumber, totalPay, method, map[string]any{
			"individual_pay": map[string]any{
				"recipient_phone": recipientPhone, "bank_code": bankCode, "bank_name": bankName, "account_number": accountNumber,
				"amount_kobo": amount, "collection_fee_kobo": collectionFee.FeeKobo,
				"nip_fee_kobo": nipFee, "recipient_gets": recipientGets,
			},
		})
		if err != nil {
			return a.wfAllowancePageError(flow, page, err), nil
		}
		if err := a.wfRoutePayment(w, r, flow, payment, method); err != nil {
			return a.wfRoutePaymentFailed(r, flow, user, err)
		}
		return nil, nil
	case "checkout", "done":
		if action == "change_method" {
			a.wfChangeMethod(w, r, flow)
			return nil, nil
		}
		http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
		return nil, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

// wfBankOptions renders the bank directory as web-flow select options from a
// search query, for the ambiguous-name picker step.
func (a *App) wfBankOptions(r *http.Request, query string) ([]webFlowOption, error) {
	banks, err := a.store.SearchBanks(r.Context(), query, 15)
	if err != nil {
		return nil, err
	}
	opts := make([]webFlowOption, 0, len(banks))
	for _, bank := range banks {
		code := bank.Code
		opts = append(opts, webFlowOption{Value: code, Label: bank.Name + " (" + code + ")"})
	}
	return opts, nil
}

// wfBankLabel renders the bank part of a review line, preferring the resolved
// name with its code in parentheses.
func wfBankLabel(payload map[string]string) string {
	if name := payload["bank_name"]; name != "" {
		if code := payload["bank_code"]; code != "" {
			return name + " (" + code + ")"
		}
		return name
	}
	return payload["bank_code"]
}

// wfActiveContributionOptions lists the user's thrift groups that have an
// unpaid current contribution, as select options.
func (a *App) wfActiveContributionOptions(r *http.Request, user store.User) ([]webFlowOption, error) {
	groups, err := a.store.RecentThriftGroupsForUser(r.Context(), user.ID, 10)
	if err != nil {
		return nil, err
	}
	var opts []webFlowOption
	for _, group := range groups {
		if group.Status != "active" {
			continue
		}
		contribution, err := a.store.CurrentThriftContributionForUser(r.Context(), group.Name, user.ID)
		if err != nil || contribution.Status == "paid" {
			continue
		}
		opts = append(opts, webFlowOption{
			Value:       group.Name,
			Label:       group.Name,
			Description: "Cycle " + strconv.FormatInt(int64(contribution.CycleNumber), 10) + " · " + domain.FormatNGN(contribution.AmountKobo),
		})
	}
	return opts, nil
}

func digitsOnly(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
