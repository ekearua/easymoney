package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/kyc"
	"whatsapp-payment-demo/internal/ports"
	"whatsapp-payment-demo/internal/store"
)

type wfInvoiceItemDraft struct {
	Description   string
	Quantity      int
	UnitPriceKobo int64
}

func wfInvoiceItemsFromPayload(payload map[string]string) ([]wfInvoiceItemDraft, error) {
	var items []wfInvoiceItemDraft
	raw := payload["invoice_items"]
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// verifyLiveness runs the G10 biometric provider over the browser flow's EDD
// capture. A missing verifier is a hard failure: an unconfigured platform must
// never grant EvEDDCompleted.
func (a *App) verifyLiveness(ctx context.Context, user store.User, sourceOfFunds string) (ports.LivenessResult, error) {
	if a.livenessVerifier == nil {
		return ports.LivenessResult{Status: ports.LivenessFailed, Message: "liveness verification is not configured"}, nil
	}
	return a.livenessVerifier.VerifyLiveness(ctx, ports.LivenessRequest{
		UserID:      user.ID.String(),
		PhoneNumber: user.WhatsAppNumber,
		CaptureRef:  "browser-edd:" + user.ID.String() + ":" + sourceOfFunds,
	})
}

func wfInvoiceItemsToPayload(items []wfInvoiceItemDraft) (string, error) {
	raw, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// =========================================================================
// invoice_create — generate an invoice for a customer
// =========================================================================

func (a *App) wfInvoiceCreateStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "merchant":
		merchants, err := a.store.ApprovedMerchantsForUser(r.Context(), user.ID)
		if err != nil {
			return page, err
		}
		if len(merchants) == 0 {
			page.Title = "No approved merchant"
			page.Intro = "Invoice generation is available after your merchant registration is approved. Register your business from the Faya menu."
			page.Done = true
			return page, nil
		}
		page.Title = "Create an invoice"
		page.Intro = "Which approved merchant should issue this invoice?"
		page.Fields = []webFlowField{{Name: "merchant_slug", Label: "Merchant", Type: "select", Required: true, Options: merchantSelectOptions(merchants)}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "customer":
		page.Title = "Invoice customer"
		page.Intro = "Who is the invoice for?"
		page.Fields = []webFlowField{
			{Name: "customer_phone", Label: "Customer WhatsApp number", Type: "tel", Required: true, Hint: "e.g. +2348012345678"},
			{Name: "customer_email", Label: "Customer email", Type: "email", Hint: "For the invoice copy (optional)"},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "items":
		// The add-one-item page: one item per POST, with what's already on the
		// invoice listed above the form. The multi-button items step this used
		// to be did not fit the stepped shell's one-primary-CTA model.
		items, err := wfInvoiceItemsFromPayload(flow.Payload)
		if err != nil {
			return page, err
		}
		page.Title = "Add an item"
		page.Intro = "Each item: description, quantity and unit price in naira."
		for _, item := range items {
			page.Review = append(page.Review, webFlowLine{
				Term: item.Description + " × " + strconv.Itoa(item.Quantity),
				Desc: domain.FormatNGN(int64(item.Quantity) * item.UnitPriceKobo),
			})
		}
		page.Fields = []webFlowField{
			{Name: "item_name", Label: "Item description", Type: "text", Required: true},
			{Name: "item_quantity", Label: "Quantity", Type: "number", Value: "1", Required: true},
			{Name: "item_price", Label: "Unit price (naira)", Type: "amount", Required: true},
		}
		// Primary action first: add another item; the summary step is where the
		// customer says the list is complete.
		page.Actions = []webFlowAction{
			{Name: "add_item", Label: "Add item"},
			{Name: "back", Label: "Back"},
		}
		return page, nil
	case "items_summary":
		// The list-is-complete page: everything on the invoice, with the CTA to
		// continue and a secondary route back to add another item.
		items, err := wfInvoiceItemsFromPayload(flow.Payload)
		if err != nil {
			return page, err
		}
		page.Title = "Invoice items"
		if len(items) == 0 {
			page.Intro = "No items yet — add the first one."
		} else {
			var total int64
			for _, item := range items {
				line := int64(item.Quantity) * item.UnitPriceKobo
				total += line
				page.Review = append(page.Review, webFlowLine{
					Term: item.Description + " × " + strconv.Itoa(item.Quantity),
					Desc: domain.FormatNGN(line),
				})
			}
			page.Review = append(page.Review, webFlowLine{Term: "Items total", Desc: domain.FormatNGN(total)})
			page.Intro = "All items on this invoice. Continue to delivery details, or add another."
		}
		page.Actions = []webFlowAction{
			{Name: "items_done", Label: "Continue"},
			{Name: "add_more", Label: "Add another item"},
		}
		return page, nil
	case "options":
		page.Title = "Delivery and due date"
		page.Fields = []webFlowField{
			{Name: "delivery_fee", Label: "Delivery fee (naira, optional)", Type: "amount", Value: flow.Payload["delivery_fee_kobo"]},
			{Name: "due_date", Label: "Due date (YYYY-MM-DD, optional)", Type: "date", Value: flow.Payload["due_date"]},
		}
		// Back from options returns to the summary; "Add another item" from the
		// summary covers the add-items route.
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back to items"}}
		return page, nil
	case "review":
		merchant, err := a.store.MerchantBySlug(r.Context(), flow.Payload["merchant_slug"])
		if err != nil {
			return page, err
		}
		items, err := wfInvoiceItemsFromPayload(flow.Payload)
		if err != nil {
			return page, err
		}
		fee := wfInt(flow.Payload["delivery_fee_kobo"])
		var total int64
		page.Review = append(page.Review,
			webFlowLine{Term: "Merchant", Desc: merchant.Name},
			webFlowLine{Term: "Customer", Desc: flow.Payload["customer_phone"] + " · " + flow.Payload["customer_email"]})
		for _, item := range items {
			line := int64(item.Quantity) * item.UnitPriceKobo
			total += line
			page.Review = append(page.Review, webFlowLine{Term: item.Description + " × " + strconv.Itoa(item.Quantity), Desc: domain.FormatNGN(line)})
		}
		if fee > 0 {
			total += fee
			page.Review = append(page.Review, webFlowLine{Term: "Delivery fee", Desc: domain.FormatNGN(fee)})
		}
		page.Review = append(page.Review, webFlowLine{Term: "Total", Desc: domain.FormatNGN(total)})
		page.Title = "Review invoice"
		page.Actions = []webFlowAction{{Name: "create", Label: "Create invoice"}}
		return page, nil
	}
	return page, fmt.Errorf("unknown invoice_create step %q", flow.Step)
}

func (a *App) wfInvoiceCreateSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "merchant":
		slug := strings.TrimSpace(r.FormValue("merchant_slug"))
		if slug == "" {
			return a.wfPageWithError(flow, page, "Choose a merchant."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["merchant_slug"] = slug
		a.wfAdvance(w, r, flow, "customer", payload)
		return nil, nil
	case "customer":
		phone, err := domain.NormalizeNigerianPhone(strings.TrimSpace(r.FormValue("customer_phone")))
		if err != nil {
			return a.wfPageWithError(flow, page, "Send a valid Nigerian WhatsApp number for the customer."), nil
		}
		if !a.conversation.InvoiceNumberAccepted(phone) {
			return a.wfPageWithError(flow, page, a.conversation.InvoiceRejectedMessage()), nil
		}
		email := strings.TrimSpace(r.FormValue("customer_email"))
		if email != "" {
			parsed, ok := validWebEmail(email)
			if !ok {
				return a.wfPageWithError(flow, page, "That email doesn't look valid."), nil
			}
			email = parsed
		}
		payload := clonePayload(flow.Payload)
		payload["customer_phone"] = phone
		payload["customer_email"] = email
		payload["invoice_items"] = "[]"
		a.wfAdvance(w, r, flow, "items", payload)
		return nil, nil
	case "items":
		// One item per POST; the customer lands on the summary afterwards.
		items, err := wfInvoiceItemsFromPayload(flow.Payload)
		if err != nil {
			return a.wfPageWithError(flow, page, "Your invoice session is invalid. Please start again."), nil
		}
		if action != "add_item" {
			return a.wfPageWithError(flow, page, "Tap Add item to record the entry."), nil
		}
		name := strings.TrimSpace(r.FormValue("item_name"))
		qty, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("item_quantity")))
		if qty < 1 {
			qty = 1
		}
		price, err := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("item_price")), 100, a.cfg.PaymentMaxKobo)
		if err != nil || name == "" || len([]rune(name)) > 120 {
			return a.wfPageWithError(flow, page, "Each item needs a description and a unit price in naira (min ₦1)."), nil
		}
		items = append(items, wfInvoiceItemDraft{Description: name, Quantity: qty, UnitPriceKobo: price})
		raw, _ := wfInvoiceItemsToPayload(items)
		payload := clonePayload(flow.Payload)
		payload["invoice_items"] = raw
		a.wfAdvance(w, r, flow, "items_summary", payload)
		return nil, nil
	case "items_summary":
		items, err := wfInvoiceItemsFromPayload(flow.Payload)
		if err != nil {
			return a.wfPageWithError(flow, page, "Your invoice session is invalid. Please start again."), nil
		}
		payload := clonePayload(flow.Payload)
		switch action {
		case "items_done":
			if len(items) == 0 {
				return a.wfPageWithError(flow, page, "Add at least one item to the invoice."), nil
			}
			raw, _ := wfInvoiceItemsToPayload(items)
			payload["invoice_items"] = raw
			a.wfAdvance(w, r, flow, "options", payload)
			return nil, nil
		case "add_more":
			a.wfAdvance(w, r, flow, "items", flow.Payload)
			return nil, nil
		case "back":
			a.wfAdvance(w, r, flow, "customer", flow.Payload)
			return nil, nil
		}
		return a.wfPageWithError(flow, page, "Choose an action."), nil
	case "options":
		if action == "back" {
			a.wfAdvance(w, r, flow, "items_summary", flow.Payload)
			return nil, nil
		}
		fee, _ := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("delivery_fee")), 0, 1<<40)
		payload := clonePayload(flow.Payload)
		payload["delivery_fee_kobo"] = strconv.FormatInt(fee, 10)
		payload["due_date"] = strings.TrimSpace(r.FormValue("due_date"))
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action != "create" {
			return a.wfPageWithError(flow, page, "Tap Create invoice to finish."), nil
		}
		merchant, err := a.store.MerchantBySlug(r.Context(), flow.Payload["merchant_slug"])
		if err != nil {
			return a.wfPageWithError(flow, page, "That merchant is no longer available."), nil
		}
		itemsDraft, err := wfInvoiceItemsFromPayload(flow.Payload)
		if err != nil || len(itemsDraft) == 0 {
			return a.wfPageWithError(flow, page, "Add at least one item."), nil
		}
		items := make([]store.InvoiceItem, 0, len(itemsDraft))
		for i, item := range itemsDraft {
			items = append(items, store.InvoiceItem{
				Description: item.Description, Quantity: item.Quantity,
				UnitPriceKobo: item.UnitPriceKobo, LineTotalKobo: int64(item.Quantity) * item.UnitPriceKobo,
				SortOrder: i + 1,
			})
		}
		fee := wfInt(flow.Payload["delivery_fee_kobo"])
		dueAt := time.Now().Add(30 * 24 * time.Hour)
		if raw := flow.Payload["due_date"]; raw != "" {
			if parsed, err := time.Parse("2006-01-02", raw); err == nil {
				dueAt = parsed
			}
		}
		invoice, err := a.store.CreateInvoice(r.Context(), store.InvoiceSpec{
			MerchantID: merchant.ID, CreatedByUserID: user.ID,
			CustomerWhatsAppNumber: flow.Payload["customer_phone"],
			CustomerEmail:          flow.Payload["customer_email"],
			DeliveryFeeKobo:        fee, DueAt: &dueAt, Items: items,
		})
		if err != nil {
			return a.wfPageWithError(flow, page, "The invoice could not be created. Please try again."), nil
		}
		a.conversation.NotifyInvoiceCustomer(r.Context(), invoice)
		link := a.cfg.BaseURL + "/invoices/" + invoice.Reference
		msg := fmt.Sprintf("Invoice created.\n\nMerchant: %s\nCustomer: %s\nTotal: %s\nReference: %s\n\nCustomer payment link: %s\nThey can also send PAY %s to Faya on WhatsApp.",
			invoice.MerchantName, invoice.CustomerWhatsAppNumber, domain.FormatNGN(invoice.TotalKobo), invoice.Reference, link, invoice.Reference)
		if err := a.wfFinish(r.Context(), flow, msg); err != nil {
			return a.wfPageWithError(flow, page, "The invoice was created but the confirmation could not be sent."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "Invoice created"
		done.DoneBody = "Reference " + invoice.Reference + " · Total " + domain.FormatNGN(invoice.TotalKobo) + ". The customer can pay from the link."
		done.DoneAction = webFlowAction{Kind: "link", Label: "View invoice", URL: link}
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

// =========================================================================
// thrift_create — start a contribution group
// =========================================================================

func (a *App) wfThriftCreateStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "name":
		page.Title = "Create a thrift group"
		page.Intro = "Give your contribution group a name members will recognise."
		page.Fields = []webFlowField{{Name: "name", Label: "Group name", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "amount":
		page.Title = "Contribution amount"
		page.Intro = fmt.Sprintf("How much does each member contribute per cycle? Between %s and %s.", domain.FormatNGN(a.cfg.PaymentMinKobo), domain.FormatNGN(a.cfg.PaymentMaxKobo))
		page.Fields = []webFlowField{{Name: "amount_kobo", Label: "Amount (naira)", Type: "amount", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "frequency":
		page.Title = "Contribution frequency"
		page.Fields = []webFlowField{{Name: "frequency", Label: "Frequency", Type: "radio", Required: true, Options: []webFlowOption{
			{Value: "weekly", Label: "Weekly"},
			{Value: "monthly", Label: "Monthly"},
		}}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "target":
		page.Title = "Group size"
		page.Intro = "How many members (including you)? Between 2 and 12."
		page.Fields = []webFlowField{{Name: "target", Label: "Members", Type: "number", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "review":
		page.Title = "Review your thrift group"
		page.Review = []webFlowLine{
			{Term: "Name", Desc: flow.Payload["thrift_name"]},
			{Term: "Contribution", Desc: domain.FormatNGN(wfInt(flow.Payload["thrift_amount_kobo"])) + " " + titleCase(flow.Payload["thrift_frequency"])},
			{Term: "Members", Desc: "1 of " + flow.Payload["thrift_target"]},
		}
		page.Actions = []webFlowAction{{Name: "create", Label: "Create group"}}
		return page, nil
	}
	return page, fmt.Errorf("unknown thrift_create step %q", flow.Step)
}

func (a *App) wfThriftCreateSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "name":
		name := strings.TrimSpace(r.FormValue("name"))
		if len([]rune(name)) < 2 || len([]rune(name)) > 60 {
			return a.wfPageWithError(flow, page, "Send a group name between 2 and 60 characters."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["thrift_name"] = name
		a.wfAdvance(w, r, flow, "amount", payload)
		return nil, nil
	case "amount":
		amount, err := domain.ParseNGNAmount(strings.TrimSpace(r.FormValue("amount_kobo")), a.cfg.PaymentMinKobo, a.cfg.PaymentMaxKobo)
		if err != nil {
			return a.wfPageWithError(flow, page, "Enter a valid contribution amount in naira."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["thrift_amount_kobo"] = strconv.FormatInt(amount, 10)
		a.wfAdvance(w, r, flow, "frequency", payload)
		return nil, nil
	case "frequency":
		frequency := strings.TrimSpace(r.FormValue("frequency"))
		if frequency != "weekly" && frequency != "monthly" {
			return a.wfPageWithError(flow, page, "Choose weekly or monthly."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["thrift_frequency"] = frequency
		a.wfAdvance(w, r, flow, "target", payload)
		return nil, nil
	case "target":
		target, err := strconv.Atoi(strings.TrimSpace(r.FormValue("target")))
		if err != nil || target < 2 || target > 12 {
			return a.wfPageWithError(flow, page, "Group size must be between 2 and 12 members."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["thrift_target"] = strconv.Itoa(target)
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action != "create" {
			return a.wfPageWithError(flow, page, "Tap Create group to finish."), nil
		}
		amount := wfInt(flow.Payload["thrift_amount_kobo"])
		target, _ := strconv.Atoi(flow.Payload["thrift_target"])
		group, err := a.store.CreateThriftGroup(r.Context(), user.ID, flow.Payload["thrift_name"], amount, flow.Payload["thrift_frequency"], target)
		if err != nil {
			return a.wfPageWithError(flow, page, "The group could not be created: "+err.Error()), nil
		}
		link := a.cfg.BaseURL + "/thrift/" + group.Name
		msg := fmt.Sprintf("Thrift group created.\n\nName: %s\nContribution: %s %s\nMembers: 1 of %d\n\nShare this link for members to join: %s\nOr tell them to send JOIN %s to Faya. When everyone has joined, send START %s to choose the payout rotation.",
			group.Name, domain.FormatNGN(group.ContributionAmountKobo), group.Frequency, group.TargetMemberCount, link, group.Name, group.Name)
		if err := a.wfFinish(r.Context(), flow, msg); err != nil {
			return a.wfPageWithError(flow, page, "The group was created but the confirmation could not be sent."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "Thrift group created"
		done.DoneBody = group.Name + " · " + domain.FormatNGN(group.ContributionAmountKobo) + " " + group.Frequency + " · " + strconv.Itoa(group.TargetMemberCount) + " members"
		done.DoneAction = webFlowAction{Kind: "link", Label: "View group page", URL: link}
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

func titleCase(value string) string {
	if value == "" {
		return value
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

// =========================================================================
// thrift_join — join a group by name
// =========================================================================

func (a *App) wfThriftJoinGroup(r *http.Request, flow store.WebFlow) (store.ThriftGroupView, error) {
	name := strings.TrimSpace(flow.Payload["thrift_name"])
	if name == "" {
		name = strings.TrimSpace(flow.Payload["group_name"])
	}
	if name == "" {
		return store.ThriftGroupView{}, fmt.Errorf("no group name")
	}
	return a.store.ThriftGroupByName(r.Context(), name)
}

func (a *App) wfThriftJoinStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "name":
		page.Title = "Join a thrift group"
		page.Intro = "Send the group name you were invited to (e.g. Office Pool)."
		page.Fields = []webFlowField{{Name: "group_name", Label: "Group name", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "review":
		group, err := a.wfThriftJoinGroup(r, flow)
		if err != nil {
			page.Title = "Group not found"
			page.Intro = "No thrift group with that name was found. Check the name and reopen from WhatsApp."
			page.Done = true
			return page, nil
		}
		if group.CreatorUserID == user.ID {
			page.Title = "You created this group"
			page.Intro = "You are already the creator of " + group.Name + ". You can invite members from the group page."
			page.Done = true
			return page, nil
		}
		page.Title = "Join " + group.Name
		page.Review = []webFlowLine{
			{Term: "Group", Desc: group.Name},
			{Term: "Contribution", Desc: domain.FormatNGN(group.ContributionAmountKobo) + " " + titleCase(group.Frequency)},
			{Term: "Members", Desc: strconv.Itoa(group.MemberCount) + " of " + strconv.Itoa(group.TargetMemberCount)},
			{Term: "Status", Desc: group.Status},
		}
		page.Actions = []webFlowAction{{Name: "join", Label: "Join group"}}
		return page, nil
	}
	return page, fmt.Errorf("unknown thrift_join step %q", flow.Step)
}

func (a *App) wfThriftJoinSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "name":
		name := strings.TrimSpace(r.FormValue("group_name"))
		if name == "" {
			return a.wfPageWithError(flow, page, "Send the group name."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["thrift_name"] = name
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action != "join" {
			return a.wfPageWithError(flow, page, "Tap Join group to confirm."), nil
		}
		group, member, err := a.store.JoinThriftGroup(r.Context(), flow.Payload["thrift_name"], user.ID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Faya could not join that thrift group: "+err.Error()), nil
		}
		msg := fmt.Sprintf("You're in.\n\nThrift: %s\nMember: %s\nMembers: %d of %d\n\nWhen the creator activates the group, Faya will show your contribution prompt.",
			group.Name, member.UserName, group.MemberCount, group.TargetMemberCount)
		if err := a.wfFinish(r.Context(), flow, msg); err != nil {
			return a.wfPageWithError(flow, page, "You joined, but the confirmation could not be sent."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "You're in " + group.Name
		done.DoneBody = "Members: " + strconv.Itoa(group.MemberCount) + " of " + strconv.Itoa(group.TargetMemberCount) + ". Wait for the creator to activate the group."
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

// =========================================================================
// onboard — first-time profile setup
// =========================================================================

func (a *App) wfOnboardStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "name":
		page.Title = "Welcome to " + a.cfg.AppName
		page.Intro = "What name should we use on your receipts?"
		page.Fields = []webFlowField{{Name: "name", Label: "Your name", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "email":
		page.Title = "Your email"
		page.Intro = "We use your email for checkout and receipts."
		page.Fields = []webFlowField{{Name: "email", Label: "Email address", Type: "email", Required: true, Value: user.Email}}
		page.Actions = []webFlowAction{{Name: "send_code", Label: "Send code"}}
		return page, nil
	case "code":
		page.Title = "Confirm your email"
		page.Intro = "Enter the 6-digit code we emailed to " + flow.Payload["email"] + "."
		page.Fields = []webFlowField{{Name: "code", Label: "6-digit code", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Verify"}, {Name: "resend", Label: "Resend code"}}
		return page, nil
	case "details":
		page.Title = "CBN Tier 1 details"
		page.Intro = "The CBN requires your date of birth, gender and residential address before we can confirm your account at Tier 1."
		page.Fields = []webFlowField{
			{Name: "dob", Label: "Date of birth (YYYY-MM-DD)", Type: "date", Required: true},
			{Name: "gender", Label: "Gender", Type: "select", Required: true, Options: []webFlowOption{
				{Value: "male", Label: "Male"}, {Value: "female", Label: "Female"},
			}},
			{Name: "address", Label: "Residential address", Type: "textarea", Required: true},
			{Name: "country_of_residence", Label: "Country of residence (2-letter code, e.g. NG)", Type: "text"},
			{Name: "expected_volume_band", Label: "Expected monthly volume", Type: "select", Options: []webFlowOption{
				{Value: kyc.VolumeBandLow, Label: "Low"}, {Value: kyc.VolumeBandMedium, Label: "Medium"},
				{Value: kyc.VolumeBandHigh, Label: "High"}, {Value: kyc.VolumeBandVeryHigh, Label: "Very high"},
			}},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "confirm":
		page.Title = "Almost done"
		page.Review = []webFlowLine{
			{Term: "Name", Desc: flow.Payload["name"]},
			{Term: "Email", Desc: flow.Payload["email"]},
			{Term: "Date of birth", Desc: flow.Payload["dob"]},
			{Term: "Gender", Desc: flow.Payload["gender"]},
			{Term: "Address", Desc: flow.Payload["address"]},
			{Term: "Account", Desc: user.WhatsAppNumber},
		}
		if flow.Payload["country_of_residence"] != "" {
			page.Review = append(page.Review, webFlowLine{Term: "Country of residence", Desc: flow.Payload["country_of_residence"]})
		}
		if flow.Payload["expected_volume_band"] != "" {
			page.Review = append(page.Review, webFlowLine{Term: "Expected volume band", Desc: flow.Payload["expected_volume_band"]})
		}
		page.Intro = "Faya uses your WhatsApp number as your account identity. Confirm to finish setup at CBN Tier 1."
		if a.cfg.InterswitchWalletsEnabled {
			account, err := a.store.StandingAccountByUser(r.Context(), user.ID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return webFlowPage{}, fmt.Errorf("load provider wallet state: %w", err)
			}
			if err == nil && account.ProvisioningStatus == "provisioned" {
				page.Review = append(page.Review, webFlowLine{Term: "Interswitch wallet", Desc: account.AccountNumber + " · " + account.BankName})
			} else if err == nil && account.ProvisioningStatus != "not_started" {
				page.Error = "Wallet creation is being checked. Please contact support before retrying."
			} else {
				page.Intro += " Create your Interswitch wallet PIN below; it is sent securely to Interswitch and is never saved by Faya."
				page.Fields = append(page.Fields,
					webFlowField{Name: "wallet_pin", Label: "Create a 4-digit wallet PIN", Type: "password", Required: true, Autocomplete: "new-password", InputMode: "numeric"},
					webFlowField{Name: "wallet_pin_confirm", Label: "Confirm wallet PIN", Type: "password", Required: true, Autocomplete: "new-password", InputMode: "numeric"},
				)
				if user.WhatsAppNumber == "" {
					page.Fields = append(page.Fields, webFlowField{Name: "wallet_mobile", Label: "Mobile number", Type: "tel", Required: true, Autocomplete: "tel"})
				}
			}
		}
		page.Actions = []webFlowAction{{Name: "confirm", Label: "Confirm my account"}}
		return page, nil
	case "return_channel":
		page.Title = "You're all set"
		page.Intro = "Choose where you'd like to continue your Faya conversation."
		origin := flow.Channel
		options := []webFlowOption{
			{Value: "whatsapp", Label: "WhatsApp", Description: "Continue in WhatsApp"},
			{Value: "instagram", Label: "Instagram", Description: "Continue in Instagram"},
			{Value: "facebookmessenger", Label: "Facebook Messenger", Description: "Continue in Messenger"},
			{Value: "tiktok", Label: "TikTok", Description: "Continue in TikTok"},
			{Value: "close", Label: "Close in-app browser", Description: "I'm done here"},
		}
		selected := origin
		if v := flow.Payload["preferred_channel"]; v != "" {
			selected = v
		}
		if selected == "" {
			selected = "whatsapp"
		}
		page.Fields = []webFlowField{{Name: "preferred_channel", Label: "Continue on", Type: "radio", Required: true, Value: selected, Options: options}}
		page.Actions = []webFlowAction{{Name: "continue", Label: "Continue"}}
		return page, nil
	}
	return page, fmt.Errorf("unknown onboard step %q", flow.Step)
}

func (a *App) wfOnboardSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "name":
		name := strings.TrimSpace(r.FormValue("name"))
		if len(name) < 2 || len(name) > 80 {
			return a.wfPageWithError(flow, page, "Send the name you would like on receipts (2-80 characters)."), nil
		}
		if err := a.store.UpdateUserName(r.Context(), user.ID, name); err != nil {
			return a.wfPageWithError(flow, page, "Could not save your name."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["name"] = name
		a.wfAdvance(w, r, flow, "email", payload)
		return nil, nil
	case "email":
		address, ok := validWebEmail(r.FormValue("email"))
		if !ok {
			return a.wfPageWithError(flow, page, "That email doesn't look quite right."), nil
		}
		if err := a.store.UpdateUserEmail(r.Context(), user.ID, address); err != nil {
			return a.wfPageWithError(flow, page, "Could not save your email."), nil
		}
		if err := a.conversation.SendEmailVerificationCode(r.Context(), user.ID, address); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		payload := clonePayload(flow.Payload)
		payload["email"] = address
		a.wfAdvance(w, r, flow, "code", payload)
		return nil, nil
	case "code":
		if action == "resend" {
			if err := a.conversation.SendEmailVerificationCode(r.Context(), user.ID, flow.Payload["email"]); err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			page := a.wfPage(flow)
			page.Title = "Confirm your email"
			page.Intro = "A fresh code is on its way to " + flow.Payload["email"] + ". Enter it below."
			page.Fields = []webFlowField{{Name: "code", Label: "6-digit code", Type: "text", Required: true}}
			page.Actions = []webFlowAction{{Name: "next", Label: "Verify"}, {Name: "resend", Label: "Resend code"}}
			return &page, nil
		}
		code := strings.TrimSpace(r.FormValue("code"))
		if err := a.conversation.VerifyEmailCode(r.Context(), user.ID, flow.Payload["email"], code); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		payload := clonePayload(flow.Payload)
		payload["email_verified"] = "1"
		a.wfAdvance(w, r, flow, "details", payload)
		return nil, nil
	case "details":
		dob := strings.TrimSpace(r.FormValue("dob"))
		gender := strings.ToLower(strings.TrimSpace(r.FormValue("gender")))
		address := strings.TrimSpace(r.FormValue("address"))
		country := strings.ToUpper(strings.TrimSpace(r.FormValue("country_of_residence")))
		volumeBand := strings.ToLower(strings.TrimSpace(r.FormValue("expected_volume_band")))
		var errs []string
		parsed, err := time.Parse("2006-01-02", dob)
		if err != nil {
			errs = append(errs, "Enter your date of birth as YYYY-MM-DD.")
		} else if parsed.After(time.Now().AddDate(-18, 0, 0)) {
			errs = append(errs, "You must be at least 18 to open a Faya account.")
		}
		if gender != "male" && gender != "female" {
			errs = append(errs, "Select your gender.")
		}
		if len([]rune(address)) < 10 || len([]rune(address)) > 240 {
			errs = append(errs, "Send an address between 10 and 240 characters.")
		}
		if country != "" && !validCountryISO(country) {
			errs = append(errs, "Enter your country of residence as a 2-letter code, for example NG.")
		}
		if volumeBand != "" && !validVolumeBand(volumeBand) {
			errs = append(errs, "Choose an expected monthly volume band from the list.")
		}
		if msg := wfFormError(errs); msg != "" {
			return a.wfPageWithError(flow, page, msg), nil
		}
		payload := clonePayload(flow.Payload)
		payload["dob"] = dob
		payload["gender"] = gender
		payload["address"] = address
		payload["country_of_residence"] = country
		payload["expected_volume_band"] = volumeBand
		a.wfAdvance(w, r, flow, "confirm", payload)
		return nil, nil
	case "confirm":
		if action != "confirm" {
			return a.wfPageWithError(flow, page, "Tap Confirm to finish."), nil
		}
		walletPIN := ""
		walletMobile := user.WhatsAppNumber
		if a.cfg.InterswitchWalletsEnabled {
			account, err := a.store.StandingAccountByUser(r.Context(), user.ID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return a.wfPageWithError(flow, page, "Could not check wallet status. Please try again."), nil
			}
			walletProvisioned := err == nil && account.ProvisioningStatus == "provisioned"
			if err == nil && account.ProvisioningStatus != "not_started" && !walletProvisioned {
				return a.wfPageWithError(flow, page, "Wallet creation is being checked. Please contact support before retrying."), nil
			}
			if !walletProvisioned {
				walletPIN = strings.TrimSpace(r.FormValue("wallet_pin"))
				confirmPIN := strings.TrimSpace(r.FormValue("wallet_pin_confirm"))
				if !isFourDigitPIN(walletPIN) || walletPIN != confirmPIN {
					return a.wfOnboardPageWithError(r, flow, user, "Enter and confirm the same 4-digit PIN. Do not send this PIN in chat."), nil
				}
				if walletMobile == "" {
					walletMobile = strings.TrimSpace(r.FormValue("wallet_mobile"))
				}
				if !validWalletMobile(walletMobile) {
					return a.wfOnboardPageWithError(r, flow, user, "Enter a valid mobile number for your Interswitch wallet."), nil
				}
			}
		}
		if err := a.store.ConfirmUserNumber(r.Context(), user.ID); err != nil {
			return a.wfPageWithError(flow, page, "Could not confirm your account. Please try again."), nil
		}
		if dob, err := time.Parse("2006-01-02", flow.Payload["dob"]); err == nil {
			if _, err := a.store.UpsertIndividualProfile(r.Context(), user.ID, flow.Payload["name"], dob, flow.Payload["address"], "", flow.Payload["gender"]); err != nil {
				return a.wfPageWithError(flow, page, "Could not save your tier 1 details. Please try again."), nil
			}
		}
		// G14: the geography and expected-activity inputs are optional, so
		// they are only written when the customer supplied one.
		if flow.Payload["country_of_residence"] != "" || flow.Payload["expected_volume_band"] != "" {
			if _, err := a.store.SetIndividualGeography(r.Context(), user.ID, flow.Payload["country_of_residence"], flow.Payload["expected_volume_band"]); err != nil {
				return a.wfPageWithError(flow, page, "Could not save your country and expected volume. Please try again."), nil
			}
		}
		if a.cfg.InterswitchWalletsEnabled {
			if err := a.provisionInterswitchWallet(
				r.Context(), user, flow.Payload["name"], flow.Payload["email"], walletMobile, walletPIN,
			); err != nil {
				a.logger.WarnContext(r.Context(), "Interswitch wallet provisioning did not complete", "user_id", user.ID, "error", err)
				return a.wfOnboardPageWithError(r, flow, user, "We couldn't confirm your Interswitch wallet yet. Do not retry wallet creation; please contact support."), nil
			}
		}
		// Completing onboarding reaches the base KYC tier (L1: channel + CBN
		// Tier-1 data confirmed), which activates the wallet, provisions a
		// standing account number, and unlocks every wallet option. Idempotent
		// — a user already at a higher tier is untouched.
		if _, err := a.store.AdvanceKYCTierTo(r.Context(), user.ID, kyc.TierL1, []string{kyc.EvChannelConfirmed, kyc.EvTier1BasicDetails}, nil); err != nil {
			return a.wfPageWithError(flow, page, "Could not finish confirming your account. Please try again."), nil
		}
		if _, err := a.store.EnsureStandingAccount(r.Context(), user.ID); err != nil {
			return a.wfPageWithError(flow, page, "Could not provision your standing account number. Try again."), nil
		}
		msg := "You're all set. Your account is confirmed (CBN Tier 1) and your Faya wallet is now active. Send MENU anytime to pay merchants, buy data, run thrift groups and more."
		if a.cfg.InterswitchWalletsEnabled {
			if account, err := a.store.StandingAccountByUser(r.Context(), user.ID); err == nil && account.ProvisioningStatus == "provisioned" {
				walletAccount := account.AccountNumber + " (" + account.BankName + ")"
				msg += "\n\nYour Interswitch wallet account is " + walletAccount + "."
			}
		}
		payload := clonePayload(flow.Payload)
		payload["completion_message"] = msg
		if payload["preferred_channel"] == "" {
			payload["preferred_channel"] = flow.Channel
		}
		a.wfAdvance(w, r, flow, "return_channel", payload)
		return nil, nil
	case "return_channel":
		preferred := strings.TrimSpace(r.FormValue("preferred_channel"))
		if preferred == "" {
			preferred = flow.Payload["preferred_channel"]
		}
		switch preferred {
		case "whatsapp", "instagram", "facebookmessenger", "tiktok", "close":
		default:
			preferred = flow.Channel
		}
		if preferred == "" {
			preferred = "whatsapp"
		}
		msg := flow.Payload["completion_message"]
		if msg == "" {
			msg = "You're all set. Your account is confirmed (CBN Tier 1) and your Faya wallet is now active. Send MENU anytime to get started."
		}
		if preferred == "close" {
			if _, _, err := a.store.CompleteWebFlow(r.Context(), flow.Token); err != nil {
				return a.wfPageWithError(flow, page, "Could not complete this flow. Please try again."), nil
			}
			if session, err := a.store.LoadSession(r.Context(), flow.UserID); err == nil && session.State == "web_flow_active" && session.Data["web_flow_token"] == flow.Token {
				session.State = "menu"
				session.Data = map[string]string{}
				_ = a.store.SaveSession(r.Context(), session)
			}
			done := a.wfPage(flow)
			done.Done = true
			done.DoneTitle = "You're all set"
			done.DoneBody = "Your " + a.cfg.AppName + " profile is complete at CBN Tier 1. You can close this browser window now."
			done.ReturnLabel = "Close browser"
			done.ReturnClose = true
			done.DoneAction = webFlowAction{Kind: "close", Label: "Close browser"}
			return &done, nil
		}
		if err := a.wfFinish(r.Context(), flow, msg, preferred); err != nil {
			return a.wfPageWithError(flow, page, "Your account is confirmed, but we could not send the chat message. Please try again."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "You're all set"
		done.DoneBody = "Your " + a.cfg.AppName + " profile is complete at CBN Tier 1. Continue in " + channelDisplayLabel(preferred) + "."
		returnLink, returnLabel := a.channelReturnLink(preferred)
		done.ReturnLabel = returnLabel
		if returnLink != "" {
			done.WhatsAppLink = returnLink
			done.DoneAction = webFlowAction{Kind: "link", Label: "Back to " + returnLabel, URL: returnLink}
		}
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

func (a *App) wfOnboardPageWithError(r *http.Request, flow store.WebFlow, user store.User, message string) *webFlowPage {
	page, err := a.wfOnboardStep(r, flow, user)
	if err != nil {
		page = a.wfPage(flow)
	}
	return a.wfPageWithError(flow, page, message)
}

func validWebEmail(input string) (string, bool) {
	trimmed := strings.TrimSpace(input)
	if !strings.Contains(trimmed, "@") || len(trimmed) > 254 || len(trimmed) < 5 {
		return "", false
	}
	return strings.ToLower(trimmed), true
}

// validCountryISO reports whether input is exactly two ASCII letters, the
// 2-letter ISO 3166-1 alpha-2 shape the G14 country fields store. Callers
// upper-case before validating.
func validCountryISO(input string) bool {
	if len(input) != 2 {
		return false
	}
	for _, r := range input {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

// validVolumeBand reports whether input is one of the expected-activity
// volume bands the G14 form offers.
func validVolumeBand(input string) bool {
	switch input {
	case kyc.VolumeBandLow, kyc.VolumeBandMedium, kyc.VolumeBandHigh, kyc.VolumeBandVeryHigh:
		return true
	}
	return false
}

// =========================================================================
// individual_upgrade — KYC profile verification
// =========================================================================

func (a *App) wfKYCProfileTier(r *http.Request, user store.User) (string, error) {
	profile, err := a.store.KYCProfileByUser(r.Context(), user.ID)
	if err != nil {
		return kyc.TierL0, nil
	}
	return profile.Tier, nil
}

func wfPhotoIDType(input string) string {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "passport", "international passport":
		return "passport"
	case "drivers_licence", "drivers licence", "drivers", "licence":
		return "drivers_licence"
	case "national_id", "national id", "national":
		return "national_id"
	case "voters_card", "voters card", "voters", "pvc":
		return "voters_card"
	}
	return ""
}

func (a *App) wfIndividualUpgradeStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	tier, _ := a.wfKYCProfileTier(r, user)
	if kyc.Order(tier) >= kyc.Order(kyc.TierL2) && flow.Step == "" {
		page.Title = "Already verified"
		page.Done = true
		page.DoneTitle = "Already verified"
		if user.AccountLevel == "individual" {
			page.DoneBody = "Your Faya individual profile is already approved at level " + tier + ". Return to WhatsApp and send MENU to continue."
		} else {
			// Tier vouches L2+ but the account label gates P2P/thrift: offer
			// a one-tap repair instead of a dead end.
			page.Done = false
			page.Intro = "Your profile is already approved at level " + tier + ", but your account label was left behind and still blocks sending money. Tap below to fix it."
			page.Actions = []webFlowAction{{Name: "heal_account", Label: "Fix my account"}}
		}
		return page, nil
	}
	switch flow.Step {
	case "", "email":
		if user.Email != "" {
			page.Title = "Verify your email"
			page.Intro = "We'll send a 6-digit code to " + user.Email + " to confirm it for your profile."
			page.Fields = []webFlowField{{Name: "email", Label: "Email address", Type: "email", Required: true, Value: user.Email}}
		} else {
			page.Title = "Verify your email"
			page.Intro = "Send the email address we should verify for your individual profile."
			page.Fields = []webFlowField{{Name: "email", Label: "Email address", Type: "email", Required: true}}
		}
		page.Actions = []webFlowAction{{Name: "send_code", Label: "Send code"}}
		return page, nil
	case "code":
		page.Title = "Enter the code"
		page.Intro = "Enter the 6-digit code emailed to " + flow.Payload["email"] + "."
		page.Fields = []webFlowField{{Name: "code", Label: "6-digit code", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Verify"}, {Name: "resend", Label: "Resend code"}}
		return page, nil
	case "profile":
		page.Title = "Your details"
		page.Intro = "Faya verifies this identity before approving your individual profile."
		page.Fields = []webFlowField{
			{Name: "legal_name", Label: "Legal name", Type: "text", Required: true},
			{Name: "dob", Label: "Date of birth (YYYY-MM-DD)", Type: "date", Required: true},
			{Name: "gender", Label: "Gender", Type: "select", Required: true, Options: []webFlowOption{
				{Value: "male", Label: "Male"}, {Value: "female", Label: "Female"},
			}},
			{Name: "address", Label: "Residential address", Type: "textarea", Required: true},
			{Name: "occupation", Label: "Occupation", Type: "text", Required: true},
			{Name: "id_slip", Label: "Photo of your NIN or BVN slip (optional)", Type: "upload",
				MediaPrompt: "Extract the 11-digit NIN or BVN number from this identity slip. Reply with only the digits.",
				Hint:        "Uploading a slip lets Xego prefill your ID number when you reach Tier 2. You can also type or say it later."},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "review":
		page.Title = "Review your profile"
		page.Review = []webFlowLine{
			{Term: "Legal name", Desc: flow.Payload["legal_name"]},
			{Term: "Date of birth", Desc: flow.Payload["dob"]},
			{Term: "Gender", Desc: flow.Payload["gender"]},
			{Term: "Address", Desc: flow.Payload["address"]},
			{Term: "Occupation", Desc: flow.Payload["occupation"]},
			{Term: "Email", Desc: flow.Payload["email"]},
		}
		if slip := flow.Payload["id_slip"]; slip != "" {
			desc := wfIDNumberFrom(slip)
			if desc == "" {
				desc = truncateRunes(slip, 80)
			}
			page.Review = append(page.Review, webFlowLine{Term: "ID slip read", Desc: desc})
		}
		page.Intro = "Submitting this profile applies a compliance screening. CBN Tier 1 approval is immediate when the screen is clean."
		page.Actions = []webFlowAction{{Name: "apply", Label: "Submit profile"}}
		return page, nil
	case "tier2":
		page.Title = "CBN Tier 2 — identity"
		page.Intro = "To reach CBN Tier 2 you need a government-issued photo ID, plus either your BVN or NIN verified against the national databases."
		page.Fields = []webFlowField{
			{Name: "photo_id_type", Label: "Government photo ID", Type: "radio", Required: true, Options: []webFlowOption{
				{Value: "passport", Label: "International passport"},
				{Value: "drivers_licence", Label: "Driver's licence"},
				{Value: "national_id", Label: "National ID card"},
				{Value: "voters_card", Label: "Voter's card (PVC)"},
			}},
			{Name: "photo_id_number", Label: "ID number", Type: "text", Required: true,
				Hint: "The number printed on your photo ID."},
			{Name: "phone_number", Label: "Phone number", Type: "tel", Required: true,
				Hint: "The phone number on your identity record."},
			{Name: "bvn", Label: "11-digit BVN", Type: "text",
				Hint: "Provide either BVN or NIN (or both)."},
			{Name: "nin", Label: "11-digit NIN", Type: "text",
				Hint: "Provide either BVN or NIN (or both)."},
			{Name: "id_slip", Label: "Upload your NIN or BVN slip", Type: "upload",
				MediaPrompt: "Extract the 11-digit NIN or BVN number from this identity slip. Reply with only the digits."},
			{Name: "id_voice", Label: "Or say the digits", Type: "voice",
				Hint: "Record a short voice note saying the number clearly."},
		}
		page.Actions = []webFlowAction{{Name: "submit_tier2", Label: "Verify and upgrade"}, {Name: "skip", Label: "Skip for now"}}
		return page, nil
	case "tier3":
		page.Title = "CBN Tier 3 — enhanced due diligence"
		page.Intro = "To reach CBN Tier 3 (uncapped) you need a structural proof of address and an enhanced due-diligence check (a real-time liveness verification plus source of funds)."
		page.Fields = []webFlowField{
			{Name: "address_proof", Label: "Utility bill reference", Type: "text", Required: true,
				Hint: "A recent utility bill reference (like a prepaid meter or account number)."},
			{Name: "source_of_funds", Label: "Primary source of funds", Type: "radio", Required: true, Options: []webFlowOption{
				{Value: "SALARY", Label: "Salary"},
				{Value: "BUSINESS", Label: "Business income"},
				{Value: "INVESTMENTS", Label: "Investments"},
				{Value: "GIFTS", Label: "Gifts"},
				{Value: "OTHER", Label: "Other"},
			}},
			{Name: "liveness", Label: "Start the real-time liveness check", Type: "radio", Required: true, Options: []webFlowOption{
				{Value: "yes", Label: "Yes, run the check"},
			}},
		}
		page.Actions = []webFlowAction{{Name: "submit_tier3", Label: "Complete due diligence"}, {Name: "skip", Label: "Skip for now"}}
		return page, nil
	case "done":
		if flow.Step == "done" {
			page.Done = true
			page.DoneTitle = "Individual profile updated"
			page.DoneBody = "Check WhatsApp for the confirmation and your new limits."
			return page, nil
		}
		page.Title = "Profile submitted"
		page.Review = nil
		if flow.Payload["upgrade_result"] == "review" {
			page.Intro = "Your profile is under review. Our compliance team is checking your screening result and will follow up."
		} else {
			page.Intro = "Your individual profile is approved at CBN Tier 1. Use the next steps to reach Tier 2 and Tier 3."
		}
		return page, nil
	}
	return page, fmt.Errorf("unknown individual_upgrade step %q", flow.Step)
}

func (a *App) wfIndividualUpgradeSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "email":
		if action == "heal_account" {
			// One-tap repair for L2+ users whose account label was left
			// behind: re-check the ladder, then align the label. The tier
			// already vouches identity, so this only heals the gate.
			tierNow, _ := a.wfKYCProfileTier(r, user)
			if kyc.Order(tierNow) < kyc.Order(kyc.TierL2) {
				return a.wfPageWithError(flow, page, "Your profile is no longer at CBN Tier 2. Complete verification below."), nil
			}
			if err := a.store.HealIndividualAccountLevel(r.Context(), user.ID); err != nil {
				return a.wfPageWithError(flow, page, "Could not fix your account. Please try again or contact support."), nil
			}
			done := a.wfPage(flow)
			done.Done = true
			done.DoneTitle = "Account fixed"
			done.DoneBody = "Your account is now marked as an approved individual. Return to WhatsApp, send MENU, and retry Send money."
			return &done, nil
		}
		address, ok := validWebEmail(r.FormValue("email"))
		if !ok {
			return a.wfPageWithError(flow, page, "That email doesn't look valid."), nil
		}
		if err := a.store.UpdateUserEmail(r.Context(), user.ID, address); err != nil {
			return a.wfPageWithError(flow, page, "Could not save your email."), nil
		}
		if err := a.conversation.SendEmailVerificationCode(r.Context(), user.ID, address); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		payload := clonePayload(flow.Payload)
		payload["email"] = address
		a.wfAdvance(w, r, flow, "code", payload)
		return nil, nil
	case "code":
		if action == "resend" {
			if err := a.conversation.SendEmailVerificationCode(r.Context(), user.ID, flow.Payload["email"]); err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			return a.wfPageWithError(flow, page, "A fresh code is on its way."), nil
		}
		if err := a.conversation.VerifyEmailCode(r.Context(), user.ID, flow.Payload["email"], strings.TrimSpace(r.FormValue("code"))); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		a.wfAdvance(w, r, flow, "profile", flow.Payload)
		return nil, nil
	case "profile":
		legalName := strings.TrimSpace(r.FormValue("legal_name"))
		dob := strings.TrimSpace(r.FormValue("dob"))
		gender := strings.ToLower(strings.TrimSpace(r.FormValue("gender")))
		address := strings.TrimSpace(r.FormValue("address"))
		occupation := strings.TrimSpace(r.FormValue("occupation"))
		var errs []string
		if len([]rune(legalName)) < 3 || len([]rune(legalName)) > 100 {
			errs = append(errs, "Send your legal name (3-100 characters).")
		}
		if parsed, err := time.Parse("2006-01-02", dob); err != nil {
			errs = append(errs, "Enter your date of birth as YYYY-MM-DD.")
		} else if parsed.After(time.Now().AddDate(-18, 0, 0)) {
			errs = append(errs, "You must be at least 18.")
		}
		if gender != "male" && gender != "female" {
			errs = append(errs, "Select your gender.")
		}
		if len([]rune(address)) < 10 || len([]rune(address)) > 240 {
			errs = append(errs, "Send an address between 10 and 240 characters.")
		}
		if len([]rune(occupation)) < 2 || len([]rune(occupation)) > 80 {
			errs = append(errs, "Send an occupation between 2 and 80 characters.")
		}
		if msg := wfFormError(errs); msg != "" {
			return a.wfPageWithError(flow, page, msg), nil
		}
		payload := clonePayload(flow.Payload)
		payload["legal_name"] = legalName
		payload["dob"] = dob
		payload["gender"] = gender
		payload["address"] = address
		payload["occupation"] = occupation
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action != "apply" {
			return a.wfPageWithError(flow, page, "Tap Submit profile to apply."), nil
		}
		user, err := a.store.UserByID(r.Context(), user.ID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not load your account."), nil
		}
		outcome, err := a.conversation.ApplyIndividualProfile(r.Context(), user, flow.Payload["legal_name"], flow.Payload["dob"], flow.Payload["gender"], flow.Payload["address"], flow.Payload["occupation"])
		if err != nil {
			return a.wfPageWithError(flow, page, "Profile submission failed: "+err.Error()), nil
		}
		payload := clonePayload(flow.Payload)
		payload["upgrade_result"] = outcome
		if outcome == "review" {
			if err := a.wfFinish(r.Context(), flow, "Your Xego individual profile is under review. Our compliance team will follow up on the screening result."); err != nil {
				return a.wfPageWithError(flow, page, "Your profile was submitted."), nil
			}
			done := a.wfPage(flow)
			done.Done = true
			done.DoneTitle = "Profile under review"
			done.DoneBody = "Our compliance team is checking your screening result and will follow up on WhatsApp."
			return &done, nil
		}
		if err := a.wfFinish(r.Context(), flow, "Your Xego individual profile is approved at CBN Tier 1. Continue in the browser to reach CBN Tier 2 (photo ID, BVN + NIN) and Tier 3 (enhanced due diligence)."); err != nil {
			return a.wfPageWithError(flow, page, "Your profile was submitted."), nil
		}
		a.wfAdvance(w, r, flow, "tier2", payload)
		return nil, nil
	case "tier2":
		if action == "skip" {
			msg := "No problem. Your Xego individual profile is CBN Tier 1 and approved. You can browse the menu; send MENU anytime."
			if err := a.wfFinish(r.Context(), flow, msg); err != nil {
				return a.wfPageWithError(flow, page, "Profile saved."), nil
			}
			done := a.wfPage(flow)
			done.Done = true
			done.DoneTitle = "Individual profile updated"
			done.DoneBody = "Your profile is CBN Tier 1 and approved. Check WhatsApp for your new limits."
			return &done, nil
		}
		if action != "submit_tier2" {
			return a.wfPageWithError(flow, page, "Verify and upgrade, or skip to stay at CBN Tier 1."), nil
		}
		photoIDType := wfPhotoIDType(r.FormValue("photo_id_type"))
		photoIDNumber := strings.TrimSpace(r.FormValue("photo_id_number"))
		phoneNumber := strings.TrimSpace(r.FormValue("phone_number"))
		bvn := strings.ReplaceAll(strings.TrimSpace(r.FormValue("bvn")), " ", "")
		ninField := strings.ReplaceAll(strings.TrimSpace(r.FormValue("nin")), " ", "")
		if slip := wfIDNumberFrom(flow.Payload["id_slip"] + " " + flow.Payload["id_voice"]); slip != "" {
			if n := strings.ReplaceAll(slip, " ", ""); len(n) == 11 {
				if len(bvn) != 11 {
					bvn = n
				} else if len(ninField) != 11 {
					ninField = n
				}
			}
		}
		var errs []string
		if photoIDType == "" {
			errs = append(errs, "Select your government photo ID type.")
		}
		if len([]rune(photoIDNumber)) < 6 || len([]rune(photoIDNumber)) > 25 {
			errs = append(errs, "Send the ID number printed on your photo ID (6-25 characters).")
		}
		phoneDigits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, phoneNumber)
		if len(phoneDigits) < 10 || len(phoneDigits) > 15 {
			errs = append(errs, "Send a valid phone number (10-15 digits).")
		}
		hasBVN := len(bvn) == 11 && strings.Trim(bvn, "0123456789") == ""
		hasNIN := len(ninField) == 11 && strings.Trim(ninField, "0123456789") == ""
		if bvn != "" && !hasBVN {
			errs = append(errs, "The BVN must be exactly 11 digits.")
		}
		if ninField != "" && !hasNIN {
			errs = append(errs, "The NIN must be exactly 11 digits.")
		}
		if !hasBVN && !hasNIN {
			errs = append(errs, "Provide either your 11-digit BVN or NIN (or both).")
		}
		if msg := wfFormError(errs); msg != "" {
			return a.wfPageWithError(flow, page, msg), nil
		}
		user, err := a.store.UserByID(r.Context(), user.ID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not load your account."), nil
		}
		if _, err := a.store.RecordCustomerVerification(r.Context(), store.CustomerVerification{
			UserID: user.ID, VerificationType: kyc.EvGovPhotoID,
			Status: "completed", Provider: "simulated",
			Result: map[string]any{"id_type": photoIDType, "id_number": photoIDNumber},
		}); err != nil {
			return a.wfPageWithError(flow, page, "Could not record your photo ID."), nil
		}
		evidence := []string{kyc.EvGovPhotoID}
		verifiedLabels := []string{}
		if hasBVN {
			if _, err := a.conversation.VerifyIndividualID(r.Context(), user, flow.Payload["legal_name"], flow.Payload["dob"], phoneDigits, "bvn", bvn); err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			evidence = append(evidence, kyc.EvBVNVerified)
			verifiedLabels = append(verifiedLabels, "BVN")
		}
		if hasNIN {
			if _, err := a.conversation.VerifyIndividualID(r.Context(), user, flow.Payload["legal_name"], flow.Payload["dob"], phoneDigits, "nin", ninField); err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			evidence = append(evidence, kyc.EvNINVerified)
			verifiedLabels = append(verifiedLabels, "NIN")
		}
		if _, err := a.store.AdvanceKYCTierTo(r.Context(), user.ID, kyc.TierL2, evidence, nil); err != nil {
			return a.wfPageWithError(flow, page, "Could not upgrade to CBN Tier 2: "+err.Error()), nil
		}
		if _, err := a.store.RecomputeRiskScore(r.Context(), user.ID); err != nil {
			return a.wfPageWithError(flow, page, "Could not refresh your risk profile."), nil
		}
		verifiedText := strings.Join(verifiedLabels, " and ")
		if err := a.wfFinish(r.Context(), flow, "Your "+verifiedText+" is verified. Your Faya individual profile is approved at CBN Tier 2. Continue in the browser to reach CBN Tier 3 (uncapped)."); err != nil {
			return a.wfPageWithError(flow, page, "Tier 2 recorded."), nil
		}
		payload := clonePayload(flow.Payload)
		a.wfAdvance(w, r, flow, "tier3", payload)
		return nil, nil
	case "tier3":
		if action == "skip" {
			msg := "No problem. Your Faya individual profile is CBN Tier 2 and approved. You can browse the menu; send MENU anytime."
			if err := a.wfFinish(r.Context(), flow, msg); err != nil {
				return a.wfPageWithError(flow, page, "Profile saved."), nil
			}
			done := a.wfPage(flow)
			done.Done = true
			done.DoneTitle = "Individual profile updated"
			done.DoneBody = "Your profile is CBN Tier 2 and approved. Check WhatsApp for your new limits."
			return &done, nil
		}
		if action != "submit_tier3" {
			return a.wfPageWithError(flow, page, "Complete the due-diligence check, or skip to stay at CBN Tier 2."), nil
		}
		addressProof := strings.TrimSpace(r.FormValue("address_proof"))
		sourceOfFunds := strings.ToUpper(strings.TrimSpace(r.FormValue("source_of_funds")))
		liveness := strings.TrimSpace(r.FormValue("liveness"))
		var errs []string
		if len([]rune(addressProof)) < 4 {
			errs = append(errs, "Send a utility bill reference (like a prepaid meter or account number).")
		}
		switch sourceOfFunds {
		case "SALARY", "BUSINESS", "INVESTMENTS", "GIFTS", "OTHER":
		default:
			errs = append(errs, "Select your primary source of funds.")
		}
		if liveness != "yes" {
			errs = append(errs, "Start the real-time liveness check to continue.")
		}
		if msg := wfFormError(errs); msg != "" {
			return a.wfPageWithError(flow, page, msg), nil
		}
		user, err := a.store.UserByID(r.Context(), user.ID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not load your account."), nil
		}
		// G10: the liveness check must pass before any Tier-3 evidence is
		// recorded, so the tier is never granted on the customer's own word.
		livenessResult, err := a.verifyLiveness(r.Context(), user, sourceOfFunds)
		if err != nil {
			return a.wfPageWithError(flow, page, "We could not complete the real-time liveness check. Please try again."), nil
		}
		if livenessResult.Status != ports.LivenessPassed {
			return a.wfPageWithError(flow, page, "The real-time liveness check did not pass. Try again, or skip to stay at CBN Tier 2."), nil
		}
		if _, err := a.store.RecordCustomerVerification(r.Context(), store.CustomerVerification{
			UserID: user.ID, VerificationType: kyc.EvAddressProof,
			Status: "completed", Provider: "simulated",
			Result: map[string]any{"reference": addressProof, "address": flow.Payload["address"]},
		}); err != nil {
			return a.wfPageWithError(flow, page, "Could not record your address proof."), nil
		}
		if _, err := a.store.RecordCustomerVerification(r.Context(), store.CustomerVerification{
			UserID: user.ID, VerificationType: kyc.EvEDDCompleted,
			Status: "completed", Provider: ports.LivenessProviderName(a.livenessVerifier),
			ProviderRef: livenessResult.ProviderRef,
			Result: map[string]any{
				"liveness":        livenessResult.Status,
				"confidence":      livenessResult.Confidence,
				"source_of_funds": sourceOfFunds,
			},
		}); err != nil {
			return a.wfPageWithError(flow, page, "Could not record the due-diligence check."), nil
		}
		if _, err := a.store.AdvanceKYCTierTo(r.Context(), user.ID, kyc.TierL3, []string{kyc.EvAddressProof, kyc.EvEDDCompleted}, nil); err != nil {
			return a.wfPageWithError(flow, page, "Could not upgrade to CBN Tier 3: "+err.Error()), nil
		}
		riskProfile, err := a.store.RecomputeRiskScore(r.Context(), user.ID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not refresh your risk profile."), nil
		}
		msg := fmt.Sprintf("Enhanced due diligence complete. Your Faya individual profile is now approved at CBN Tier 3 (uncapped). Risk profile: %s. Send MENU anytime.", strings.ToUpper(riskProfile.RiskBand))
		if err := a.wfFinish(r.Context(), flow, msg); err != nil {
			return a.wfPageWithError(flow, page, "Due diligence recorded."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "Individual profile updated"
		done.DoneBody = "Your profile is now CBN Tier 3 (uncapped). Check WhatsApp for the confirmation and your new limits."
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

// =========================================================================
// merchant_register — submit a business for approval
// =========================================================================

func (a *App) wfMerchantRegisterStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "email":
		page.Title = "Register your business"
		page.Intro = "First, the email address we should verify and use for merchant updates."
		page.Fields = []webFlowField{{Name: "email", Label: "Email address", Type: "email", Required: true, Value: user.Email}}
		page.Actions = []webFlowAction{{Name: "send_code", Label: "Send code"}}
		return page, nil
	case "code":
		page.Title = "Verify your email"
		page.Intro = "Enter the 6-digit code emailed to " + flow.Payload["email"] + "."
		page.Fields = []webFlowField{{Name: "code", Label: "6-digit code", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Verify"}, {Name: "resend", Label: "Resend code"}}
		return page, nil
	case "name":
		page.Title = "Business name"
		page.Fields = []webFlowField{{Name: "business_name", Label: "Business or merchant name", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "category":
		page.Title = "Business category"
		page.Intro = "What does the business do? Examples: Food, Retail, Services, Health, Education, Logistics."
		page.Fields = []webFlowField{{Name: "category", Label: "Category", Type: "text", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "description":
		page.Title = "Business description"
		page.Intro = "Briefly describe what the business sells or does. One sentence is enough."
		page.Fields = []webFlowField{{Name: "description", Label: "Description", Type: "textarea", Required: true}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "review":
		page.Title = "Review your registration"
		page.Review = []webFlowLine{
			{Term: "Business", Desc: flow.Payload["business_name"]},
			{Term: "Category", Desc: flow.Payload["category"]},
			{Term: "Description", Desc: flow.Payload["description"]},
			{Term: "Email", Desc: flow.Payload["email"]},
		}
		page.Intro = "Faya reviews every merchant before it can start collecting payments."
		page.Actions = []webFlowAction{{Name: "submit", Label: "Submit for approval"}}
		return page, nil
	}
	return page, fmt.Errorf("unknown merchant_register step %q", flow.Step)
}

func (a *App) wfMerchantRegisterSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "email":
		address, ok := validWebEmail(r.FormValue("email"))
		if !ok {
			return a.wfPageWithError(flow, page, "That email doesn't look valid."), nil
		}
		if err := a.store.UpdateUserEmail(r.Context(), user.ID, address); err != nil {
			return a.wfPageWithError(flow, page, "Could not save your email."), nil
		}
		if err := a.conversation.SendEmailVerificationCode(r.Context(), user.ID, address); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		payload := clonePayload(flow.Payload)
		payload["email"] = address
		a.wfAdvance(w, r, flow, "code", payload)
		return nil, nil
	case "code":
		if action == "resend" {
			if err := a.conversation.SendEmailVerificationCode(r.Context(), user.ID, flow.Payload["email"]); err != nil {
				return a.wfPageWithError(flow, page, err.Error()), nil
			}
			return a.wfPageWithError(flow, page, "A fresh code is on its way."), nil
		}
		if err := a.conversation.VerifyEmailCode(r.Context(), user.ID, flow.Payload["email"], strings.TrimSpace(r.FormValue("code"))); err != nil {
			return a.wfPageWithError(flow, page, err.Error()), nil
		}
		payload := clonePayload(flow.Payload)
		payload["email_verified"] = "1"
		a.wfAdvance(w, r, flow, "name", payload)
		return nil, nil
	case "name":
		name := strings.TrimSpace(r.FormValue("business_name"))
		if len([]rune(name)) < 2 || len([]rune(name)) > 80 {
			return a.wfPageWithError(flow, page, "Send the merchant or business name (2-80 characters)."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["business_name"] = name
		a.wfAdvance(w, r, flow, "category", payload)
		return nil, nil
	case "category":
		category := strings.TrimSpace(r.FormValue("category"))
		if len([]rune(category)) < 2 || len([]rune(category)) > 50 {
			return a.wfPageWithError(flow, page, "Send a short business category, e.g. Food, Retail, Services."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["category"] = category
		a.wfAdvance(w, r, flow, "description", payload)
		return nil, nil
	case "description":
		description := strings.TrimSpace(r.FormValue("description"))
		if len([]rune(description)) < 10 || len([]rune(description)) > 240 {
			return a.wfPageWithError(flow, page, "Send a description between 10 and 240 characters."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["description"] = description
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action != "submit" {
			return a.wfPageWithError(flow, page, "Tap Submit for approval to finish."), nil
		}
		request, err := a.store.CreateMerchantRegistration(r.Context(), user.ID, flow.Payload["business_name"], flow.Payload["category"], flow.Payload["description"], flow.Payload["email"])
		if err != nil {
			return a.wfPageWithError(flow, page, "Registration failed: "+err.Error()), nil
		}
		msg := fmt.Sprintf("Merchant registration submitted.\n\nBusiness: %s\nCategory: %s\nReference: %s\nStatus: Awaiting approval\n\nFaya will use your verified email for follow-up.",
			request.BusinessName, request.Category, request.Reference)
		if err := a.wfFinish(r.Context(), flow, msg); err != nil {
			return a.wfPageWithError(flow, page, "Registration submitted."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "Registration submitted"
		done.DoneBody = request.BusinessName + " · Reference " + request.Reference + " · Awaiting approval"
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}

// =========================================================================
// kyb_request — self-service business tier upgrade
// =========================================================================

// dnfbpSegments are the CBN-listed designated non-financial businesses and
// professions a merchant self-certifies against during KYB so the compliance
// team can apply enhanced due diligence to high-risk categories.
var dnfbpSegments = []string{"Real estate", "Hospitality", "Luxury retail", "Supermarkets"}

func (a *App) wfKYBRequestStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	switch flow.Step {
	case "", "merchant":
		merchants, err := a.store.ApprovedMerchantsForUser(r.Context(), user.ID)
		if err != nil {
			return page, err
		}
		if len(merchants) == 0 {
			page.Title = "No approved merchant"
			page.Intro = "You need an approved merchant before requesting a business tier upgrade. Register a business from the Faya menu."
			page.Done = true
			return page, nil
		}
		page.Title = "Request a business upgrade"
		page.Intro = "Which merchant do you want to request an upgrade for?"
		page.Fields = []webFlowField{{Name: "merchant_slug", Label: "Merchant", Type: "select", Required: true, Options: merchantSelectOptions(merchants)}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}}
		return page, nil
	case "corporate":
		page.Title = "Corporate documents"
		page.Intro = "Your CAC registration number and business TIN, plus a photo of each certificate so the compliance team can check them against the register."
		page.Fields = []webFlowField{
			{Name: "cac_reg_number", Label: "CAC registration number", Type: "text", Required: true,
				Value: flow.Payload["cac_reg_number"], Hint: "The RC or CAC number on the certificate, for example RC1234567."},
			{Name: "cac_document", Label: "CAC certificate", Type: "upload", Value: flow.Payload["cac_document"],
				MediaPrompt: "Read this company registration certificate. Reply with the RC or CAC registration number and the registered company name, on one line."},
			{Name: "tin", Label: "Business TIN", Type: "text", Required: true, Value: flow.Payload["tin"]},
			{Name: "tin_document", Label: "TIN certificate", Type: "upload", Value: flow.Payload["tin_document"],
				MediaPrompt: "Read this Tax Identification Number certificate. Reply with the TIN and the taxpayer name, on one line."},
			{Name: "country_of_operation", Label: "Country of operation (2-letter code, e.g. NG)", Type: "text", Value: flow.Payload["country_of_operation"]},
			{Name: "expected_volume_band", Label: "Expected monthly volume", Type: "select", Value: flow.Payload["expected_volume_band"], Options: []webFlowOption{
				{Value: kyc.VolumeBandLow, Label: "Low"}, {Value: kyc.VolumeBandMedium, Label: "Medium"},
				{Value: kyc.VolumeBandHigh, Label: "High"}, {Value: kyc.VolumeBandVeryHigh, Label: "Very high"},
			}},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "owners":
		page.Title = "Beneficial owners"
		page.Intro = "List every beneficial owner — anyone who owns or controls 25% or more — and the business's operating address."
		page.Fields = []webFlowField{
			{Name: "beneficial_owners", Label: "Beneficial owners", Type: "textarea", Required: true, Value: flow.Payload["beneficial_owners"],
				Hint: "One per line: full name and shareholding."},
			{Name: "business_address", Label: "Business address", Type: "textarea", Required: true, Value: flow.Payload["business_address"]},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "location":
		page.Title = "Operating address and location"
		page.Intro = "Upload a recent utility bill for the operating address, then confirm where you are right now. Your position is what lets us check the address really is this business's."
		page.Fields = []webFlowField{
			{Name: "address_document", Label: "Utility bill for the operating address", Type: "upload", Value: flow.Payload["address_document"],
				MediaPrompt: "Read this utility bill. Reply with the account or meter reference and the service address printed on it, on one line."},
			{Name: "location", Label: "Where you are now", Type: "location", Value: flow.Payload["location_summary"],
				Hint: "Your browser asks for permission once. Faya records only the position and the time."},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "compliance":
		page.Title = "SCUML and risk category"
		page.Intro = "Send your SCUML (Special Control Unit against Money Laundering) registration number, and tell us if the business operates in a designated non-financial business or profession (DNFBP): " + strings.Join(dnfbpSegments, ", ") + "."
		page.Fields = []webFlowField{
			{Name: "scuml_number", Label: "SCUML registration number", Type: "text", Required: true, Value: flow.Payload["scuml_number"]},
			{Name: "dnfbp", Label: "Designated non-financial business?", Type: "select", Required: true, Value: flow.Payload["dnfbp"], Options: []webFlowOption{{Value: "No", Label: "No"}, {Value: "Yes", Label: "Yes"}}},
		}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "note":
		page.Title = "Upgrade note (optional)"
		page.Intro = "Anything the compliance team should know? You can leave this empty."
		page.Fields = []webFlowField{{Name: "note", Label: "Note", Type: "textarea", Value: flow.Payload["note"]}}
		page.Actions = []webFlowAction{{Name: "next", Label: "Continue"}, {Name: "back", Label: "Back"}}
		return page, nil
	case "review":
		merchant, err := a.store.MerchantBySlug(r.Context(), flow.Payload["merchant_slug"])
		if err != nil {
			return page, err
		}
		page.Title = "Review upgrade request"
		docs := a.wfKYBDocumentsFromPayload(flow.Payload)
		page.Review = []webFlowLine{
			{Term: "Merchant", Desc: merchant.Name},
			{Term: "CAC registration", Desc: flow.Payload["cac_reg_number"]},
			{Term: "Business TIN", Desc: flow.Payload["tin"]},
			{Term: "Beneficial owners", Desc: flow.Payload["beneficial_owners"]},
			{Term: "Business address", Desc: flow.Payload["business_address"]},
			{Term: "SCUML", Desc: flow.Payload["scuml_number"]},
			{Term: "DNFBP category", Desc: flow.Payload["dnfbp"]},
			{Term: "Documents attached", Desc: wfDocumentSummary(docs)},
			{Term: "Location", Desc: orPlaceholder(flow.Payload["location_summary"], "not confirmed")},
			{Term: "Note", Desc: flow.Payload["note"]},
		}
		page.Intro = "The compliance team reviews these documents before any tier changes. Evidence counts only once a reviewer has checked the document behind it."
		page.Actions = []webFlowAction{{Name: "submit", Label: "Request upgrade"}}
		return page, nil
	}
	return page, fmt.Errorf("unknown kyb_request step %q", flow.Step)
}

func (a *App) wfKYBRequestSubmit(w http.ResponseWriter, r *http.Request, flow store.WebFlow, user store.User, action string) (*webFlowPage, error) {
	page := a.wfPage(flow)
	// Back walks the chain one step, keeping everything already collected.
	if action == "back" {
		prev, ok := wfKYBPreviousStep(flow.Step)
		if !ok {
			return a.wfPageWithError(flow, page, "This is the first step; there is nothing to go back to."), nil
		}
		a.wfAdvance(w, r, flow, prev, flow.Payload)
		return nil, nil
	}
	switch flow.Step {
	case "", "merchant":
		slug := strings.TrimSpace(r.FormValue("merchant_slug"))
		if slug == "" {
			return a.wfPageWithError(flow, page, "Choose a merchant."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["merchant_slug"] = slug
		a.wfAdvance(w, r, flow, "corporate", payload)
		return nil, nil
	case "corporate":
		cacReg := strings.TrimSpace(r.FormValue("cac_reg_number"))
		tin := strings.ReplaceAll(strings.TrimSpace(r.FormValue("tin")), " ", "")
		country := strings.ToUpper(strings.TrimSpace(r.FormValue("country_of_operation")))
		volumeBand := strings.ToLower(strings.TrimSpace(r.FormValue("expected_volume_band")))
		cacDoc := strings.TrimSpace(flow.Payload["cac_document"])
		tinDoc := strings.TrimSpace(flow.Payload["tin_document"])
		// An uploaded certificate can supply a number the customer could not
		// find, but the typed value always wins: the reading is the document
		// behind the claim, never a replacement for the claim.
		if cacReg == "" {
			cacReg = wfCorporateNumberFrom(cacDoc)
		}
		if tin == "" {
			tin = wfTINFromDocument(tinDoc)
		}
		var errs []string
		if len([]rune(cacReg)) < 6 || len([]rune(cacReg)) > 40 {
			errs = append(errs, "Send your CAC registration number (RC or CAC number), or upload the certificate so we can read it.")
		}
		if len([]rune(tin)) < 8 || len([]rune(tin)) > 20 {
			errs = append(errs, "Send your business TIN, or upload the certificate so we can read it.")
		}
		if country != "" && !validCountryISO(country) {
			errs = append(errs, "Enter the country of operation as a 2-letter code, for example NG.")
		}
		if volumeBand != "" && !validVolumeBand(volumeBand) {
			errs = append(errs, "Choose an expected monthly volume band from the list.")
		}
		if msg := wfFormError(errs); msg != "" {
			return a.wfPageWithError(flow, page, msg), nil
		}
		payload := clonePayload(flow.Payload)
		payload["cac_reg_number"] = cacReg
		payload["tin"] = tin
		payload["country_of_operation"] = country
		payload["expected_volume_band"] = volumeBand
		a.wfAdvance(w, r, flow, "owners", payload)
		return nil, nil
	case "owners":
		owners := strings.TrimSpace(r.FormValue("beneficial_owners"))
		address := strings.TrimSpace(r.FormValue("business_address"))
		if len([]rune(owners)) < 5 || len([]rune(address)) < 10 {
			return a.wfPageWithError(flow, page, "List each beneficial owner (25%+) and a full business address."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["beneficial_owners"] = owners
		payload["business_address"] = address
		a.wfAdvance(w, r, flow, "location", payload)
		return nil, nil
	case "location":
		// One of the two proofs is enough to move on: a utility bill the
		// reviewer can read, or a position this device reported. Requiring
		// both would strand a customer whose browser blocked the permission
		// prompt, and requiring neither would make the step decorative.
		addressDoc := strings.TrimSpace(flow.Payload["address_document"])
		confirmed := strings.TrimSpace(flow.Payload["location_confirmed"]) == "1"
		if addressDoc == "" && !confirmed {
			return a.wfPageWithError(flow, page, "Upload a utility bill, or confirm your current location, before continuing."), nil
		}
		a.wfAdvance(w, r, flow, "compliance", flow.Payload)
		return nil, nil
	case "compliance":
		scuml := strings.ReplaceAll(strings.TrimSpace(r.FormValue("scuml_number")), " ", "")
		dnfbp := strings.TrimSpace(r.FormValue("dnfbp"))
		if len([]rune(scuml)) < 5 || len([]rune(scuml)) > 30 {
			return a.wfPageWithError(flow, page, "Send your SCUML registration number before continuing."), nil
		}
		if dnfbp != "Yes" && dnfbp != "No" {
			return a.wfPageWithError(flow, page, "Tell us whether the business is a designated non-financial business (Yes or No)."), nil
		}
		payload := clonePayload(flow.Payload)
		payload["scuml_number"] = scuml
		payload["dnfbp"] = dnfbp
		a.wfAdvance(w, r, flow, "note", payload)
		return nil, nil
	case "note":
		payload := clonePayload(flow.Payload)
		payload["note"] = strings.TrimSpace(r.FormValue("note"))
		a.wfAdvance(w, r, flow, "review", payload)
		return nil, nil
	case "review":
		if action != "submit" {
			return a.wfPageWithError(flow, page, "Tap Request upgrade to submit."), nil
		}
		merchant, err := a.store.MerchantBySlug(r.Context(), flow.Payload["merchant_slug"])
		if err != nil {
			return a.wfPageWithError(flow, page, "That merchant is no longer available."), nil
		}
		profile, err := a.store.EnsureKYBProfile(r.Context(), merchant.ID)
		if err != nil {
			return a.wfPageWithError(flow, page, "Could not load the merchant's KYB position."), nil
		}
		next := store.NextBusinessTier(profile.Tier)
		if next == "" {
			return a.wfPageWithError(flow, page, "This merchant is already at the highest business tier (B3)."), nil
		}
		// Documents first, then the request: replacing a document clears any
		// earlier reviewer disposition, so the request must be built from the
		// documents that are actually on file now.
		docs := a.wfKYBDocumentsFromPayload(flow.Payload)
		if err := a.store.UpsertKYBDocuments(r.Context(), merchant.ID, docs); err != nil {
			return a.wfPageWithError(flow, page, "The upgrade documents could not be saved."), nil
		}
		// G14: the country of operation and expected-volume band are optional
		// inputs, persisted only when the merchant supplied one.
		if flow.Payload["country_of_operation"] != "" || flow.Payload["expected_volume_band"] != "" {
			if err := a.store.SetBusinessGeography(r.Context(), merchant.ID, flow.Payload["country_of_operation"], flow.Payload["expected_volume_band"]); err != nil {
				return a.wfPageWithError(flow, page, "The country and expected volume could not be saved."), nil
			}
		}
		// The request carries exactly the evidence the submitted documents
		// justify - never the tier's whole requirement list, which would let an
		// operator approve a tier with nothing behind it.
		evidence := store.DeriveKYBEvidence(docs)
		if len(evidence) == 0 {
			return a.wfPageWithError(flow, page, "Attach at least one corporate document before requesting an upgrade."), nil
		}
		note := strings.TrimSpace(flow.Payload["note"])
		if docs.DNFBP {
			if note == "" {
				note = "Business self-certified as a designated non-financial business or profession"
			} else {
				note += " | Business self-certified as a DNFBP"
			}
		}
		if _, err := a.store.RequestKYBAdvancement(r.Context(), merchant.ID, evidence, note); err != nil {
			return a.wfPageWithError(flow, page, "The upgrade request failed: "+err.Error()), nil
		}
		msg := "Your upgrade request for " + merchant.Name + " was sent with " + strconv.Itoa(len(evidence)) + " of 5 corporate documents (" + strings.Join(evidence, ", ") + "). The compliance team verifies each document before any tier changes."
		if err := a.wfFinish(r.Context(), flow, msg); err != nil {
			return a.wfPageWithError(flow, page, "Upgrade request submitted."), nil
		}
		done := a.wfPage(flow)
		done.Done = true
		done.DoneTitle = "Upgrade requested"
		done.DoneBody = merchant.Name + " upgrade request submitted for review."
		return &done, nil
	}
	return a.wfPageWithError(flow, page, "This flow has finished. Reopen it from WhatsApp."), nil
}
