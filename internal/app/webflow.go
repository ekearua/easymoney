package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"whatsapp-payment-demo/internal/domain"
	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

// webFlowAction is one button on a web-flow page. Kind "submit" posts the
// form back with the action value; kind "link" opens a URL (used on done
// pages for the receipt and return-to-chat). On a stepped page the actions
// render as a sticky bar whose first entry is the dominant call to action and
// whose remaining entries are secondary, so a step's primary action belongs
// first — retries, skips, and back links come after it.
type webFlowAction struct {
	Kind  string // "submit" (default) | "link"
	Name  string
	Label string
	URL   string
	// FeeBPS/FeeFixed/FeeCap carry the card collection-fee parameters so the
	// one-page JS can re-label the buttons live as the amount is edited. Zero
	// FeeBPS leaves the label static (fine on review-only pages where the
	// amount cannot change). FeeSkip marks buttons whose fee channel differs
	// (bank transfer), so the JS leaves them alone.
	FeeBPS   int64
	FeeFixed int64
	FeeCap   int64
	FeeSkip  bool
}

type webFlowOption struct {
	Value       string
	Label       string
	Description string
	// Group labels an optgroup when the field's Group flag is set (cascading
	// selects); options must be built consecutively per group.
	Group string
	// Kind and Keywords are optional presentation hints. Bill-category cards
	// use Kind to choose an icon and Keywords to power the on-page filter.
	Kind     string
	Keywords string
}

// webFlowSavedBill is one saved bill on the Airtime/Data/Bills chooser.
type webFlowSavedBill struct {
	Action       string
	BillerName   string
	CustomerID   string
	CategoryName string
	ItemName     string
	Kind         string
}

type webFlowField struct {
	Name         string
	Label        string
	Type         string // text | email | tel | number | date | password | amount | textarea | select | radio | hidden | upload | voice | aisearch
	Value        string
	Hint         string
	Required     bool
	Autocomplete string
	InputMode    string
	Options      []webFlowOption
	// MediaPrompt is the OCR instruction sent with an upload field's image to
	// ports.ImageReader. Voice fields always transcribe speech to text.
	MediaPrompt string
	// BarIcon opts an upload/voice field out of the stacked media sections and
	// renders it as one icon button (file / camera / mic) inside the AI search
	// bar the template draws when any field carries this marker. The form that
	// backs each icon is the ordinary /media form, unchanged.
	BarIcon string // "" (section) | "file" | "camera" | "mic"
	// OptionsClass adds a class to a select's <select> element so a step can
	// restyle it in place (the AI bar reflows the merchant select beneath it).
	OptionsClass string
	// Group marks the field's options with an optgroup heading (cascading
	// selects): with Type "select" and Group set, each option's Group value
	// names its <optgroup label="…">. The data flow uses this to offer every
	// network's plans on one page without a server round-trip between network
	// and plan.
	Group bool
}

type webFlowLine struct {
	Term string
	Desc string
}

// wfOnePageFlows lists the flows whose fresh path is a single page. Legacy
// step keys ("amount", "review", …) keep rendering for in-flight flows
// created before the cut — the one-page marker changes only where a fresh
// flow starts.
var wfOnePageFlows = map[string]bool{
	service.WebFlowPay:              true,
	service.WebFlowPayInvoice:       true,
	service.WebFlowThriftContribute: true,
	service.WebFlowTopup:            true,
}

// wfPaymentStepKey names the step where a money flow's payment-method buttons
// render: the combined start page for one-page flows, the review step for the
// rest. Reopen-for-retry and change-method target it so a cancelled gateway
// attempt always lands the customer back on the page where they can pay again.
func wfPaymentStepKey(flowType string) string {
	if wfOnePageFlows[flowType] {
		return ""
	}
	return "review"
}

// hasAIBar reports whether the page should render the AI search bar: true
// when any field carries a BarIcon marker.
func hasAIBar(fields []webFlowField) bool {
	for _, f := range fields {
		if f.BarIcon != "" {
			return true
		}
	}
	return false
}

// webFlowStepLabel is one node of the horizontal progress stepper rendered
// on payment flows. State is "done" | "current" | "todo"; Dot carries the
// glyph inside the circle (checkmark for done, position number otherwise).
type webFlowStepLabel struct {
	Label string
	State string
	Dot   string
}

// webFlowPage is the data for the shared webflow.html template.
type webFlowPage struct {
	AppName  string
	FlowType string
	Token    string
	Title    string
	Intro    string
	Error    string
	Fields   []webFlowField
	Review   []webFlowLine
	Actions  []webFlowAction
	// Bill chooser presentation: populated while products, providers, plan
	// validity groups, or items render as selectable cards instead of fields.
	IsBillChooser       bool
	BillChooserTitle    string
	BillChooserPrompt   string
	BillChoiceField     string
	BillCategories      []webFlowOption
	QuickBillCategories []webFlowOption
	SavedBills          []webFlowSavedBill
	WhatsAppLink        string
	ReturnLabel         string
	ReturnAppURL        string
	ReturnFallbackURL   string
	ReturnClose         bool
	BaseURL             string
	// Step is the flow step this page actually represents. A render-time
	// auto-skip advances the flow past a step the customer never sees, so the
	// stepper follows this rather than the caller's pre-skip flow row.
	Step string
	// Steps renders the horizontal progress stepper. A non-empty Steps with
	// more than one node renders the stepper; the stepped CSS layer itself is
	// switched on by Shell.
	Steps []webFlowStepLabel
	// Shell switches the page to the stepped flow CSS layer (card inputs,
	// sticky action bar, stepper styles) without implying a stepper: one-page
	// flows walk the same shell but hide the progress bar, so the two concerns
	// must not share one field.
	Shell bool
	// Done renders the completion state instead of a form.
	Done       bool
	DoneTitle  string
	DoneBody   string
	DoneAction webFlowAction
	Expired    bool
}

// wfFlowLayout is one flow's stepper: its node labels, plus the map from the
// flow's internal step key to the node that key represents. Every step key a
// flow's step and submit switches handle belongs here — an unmapped key parks
// the stepper on the last node, which is exactly the disagreement between page
// and progress bar this map exists to prevent (TestFlowStepMapsCoverSteps
// pins that). One-page flows (wfOnePageFlows) keep a layout record for their
// legacy step keys but never render the stepper.
type wfFlowLayout struct {
	labels []string
	at     map[string]int
}

// wfFlowLayouts lists every flow that walks the stepped shell. Money, KYC,
// and thrift flows all use it. Invoice creation does too: its items step is
// split into an add-one-item page and an items summary so each step carries a
// single primary action.
var wfFlowLayouts = map[string]wfFlowLayout{
	// One-page flows (wfOnePageFlows): the fresh path is a single page —
	// fields and payment-method buttons together — so the stepper hides.
	// The maps keep every legacy step key rendering for in-flight flows
	// minted before the cut; those flows walk the same nodes as before.
	service.WebFlowPay:              {[]string{"Pay"}, map[string]int{"": 0, "merchant": 0, "item": 0, "qty": 0, "custom_fields": 0, "amount": 0, "review": 0, "wallet_pin": 0, "checkout": 0, "done": 0}},
	service.WebFlowPayInvoice:       {[]string{"Pay"}, map[string]int{"": 0, "amount": 0, "review": 0, "checkout": 0, "done": 0}},
	service.WebFlowThriftContribute: {[]string{"Pay"}, map[string]int{"": 0, "group": 0, "review": 0, "checkout": 0, "done": 0}},
	service.WebFlowData:             {[]string{"Product", "Provider", "Plan", "Details", "Review"}, map[string]int{"": 0, "product": 0, "category": 0, "biller": 1, "provider": 1, "validity": 2, "item": 2, "network": 1, "plan": 2, "customer": 3, "phone": 3, "review": 4, "checkout": 4, "done": 4}},
	service.WebFlowTopup:            {[]string{"Pay"}, map[string]int{"": 0, "amount": 0, "review": 0, "checkout": 0, "done": 0}},
	service.WebFlowIndividualPay:    {[]string{"Recipient", "Pay"}, map[string]int{"": 0, "phone": 0, "amount": 1, "bank": 1, "bank_pick": 1, "account": 1, "review": 1, "checkout": 1, "done": 1}},
	// KYC / onboarding: identity and profile setup walk the same shell.
	service.WebFlowOnboard:           {[]string{"Name", "Email", "Verify", "Details", "Confirm", "Return"}, map[string]int{"": 0, "name": 0, "email": 1, "code": 2, "details": 3, "confirm": 4, "return_channel": 5, "done": 5}},
	service.WebFlowIndividualUpgrade: {[]string{"Email", "Verify", "Profile", "Review", "CBN Tier 2", "CBN Tier 3"}, map[string]int{"": 0, "email": 0, "code": 1, "profile": 2, "review": 3, "tier2": 4, "tier3": 5, "done": 5}},
	service.WebFlowMerchantRegister:  {[]string{"Email", "Verify", "Name", "Category", "About", "Review"}, map[string]int{"": 0, "email": 0, "code": 1, "name": 2, "category": 3, "description": 4, "review": 5, "done": 5}},
	service.WebFlowKYBRequest:        {[]string{"Merchant", "Corporate", "Owners", "Location", "Compliance", "Note", "Review"}, map[string]int{"": 0, "merchant": 0, "corporate": 1, "owners": 2, "location": 3, "compliance": 4, "note": 5, "review": 6, "done": 6}},
	// Thrift: creating a group walks the contribution terms; joining is a
	// two-step confirm of the group the customer was invited to.
	service.WebFlowThriftCreate: {[]string{"Name", "Amount", "Frequency", "Size", "Review"}, map[string]int{"": 0, "name": 0, "amount": 1, "frequency": 2, "target": 3, "review": 4, "done": 4}},
	service.WebFlowThriftJoin:   {[]string{"Group", "Join"}, map[string]int{"": 0, "name": 0, "review": 1, "done": 1}},
	// Invoice creation: items are added one at a time, then confirmed on a
	// summary before delivery options.
	service.WebFlowInvoiceCreate: {[]string{"Merchant", "Customer", "Items", "Options", "Review"}, map[string]int{"": 0, "merchant": 0, "customer": 1, "items": 2, "items_summary": 2, "options": 3, "review": 4, "done": 4}},
}

// wfFlowSteps returns the stepper labels for a stepped web flow, mapped from
// its internal step key. Flows with no layout get (nil, false) and keep the
// plain layout.
func wfFlowSteps(flowType, step string) ([]webFlowStepLabel, bool) {
	lay, ok := wfFlowLayouts[flowType]
	if !ok {
		return nil, false
	}
	cur, ok := lay.at[step]
	if !ok {
		cur = len(lay.labels) - 1
	}
	out := make([]webFlowStepLabel, len(lay.labels))
	for i, label := range lay.labels {
		switch {
		case i < cur:
			out[i] = webFlowStepLabel{Label: label, State: "done", Dot: "✓"}
		case i == cur:
			out[i] = webFlowStepLabel{Label: label, State: "current", Dot: strconv.Itoa(i + 1)}
		default:
			out[i] = webFlowStepLabel{Label: label, State: "todo", Dot: strconv.Itoa(i + 1)}
		}
	}
	return out, true
}

// wfDecorate fills the render-invariant page fields and attaches the flow
// stepper. Called on every render path (GET, submit re-render, failure
// re-render) so the stepper can never drift from the flow state.
func (a *App) wfDecorate(page *webFlowPage, flow store.WebFlow) {
	page.Token = flow.Token
	page.AppName = a.cfg.AppName
	page.ReturnAppURL = a.channelReturnAppLink(flow.Channel)
	page.ReturnFallbackURL = a.channelReturnFallback(flow.Channel)
	if page.WhatsAppLink == "" {
		link, label := a.channelReturnLink(flow.Channel)
		page.WhatsAppLink = link
		if page.ReturnLabel == "" {
			page.ReturnLabel = label
		}
	} else if page.ReturnLabel == "" {
		page.ReturnLabel = channelDisplayLabel(flow.Channel)
	}
	page.BaseURL = a.cfg.BaseURL
	if page.Done || page.Expired {
		return
	}
	// Every flow with a stepper layout walks the stepped shell — including
	// one-page flows, whose Steps are cleared below.
	if _, ok := wfFlowLayouts[flow.FlowType]; ok {
		page.Shell = true
	}
	// Handlers that never set a step (KYC/onboarding pages, error re-renders of
	// a step that did not advance) keep the flow's own step.
	if page.Step == "" {
		page.Step = flow.Step
	}
	if steps, ok := wfFlowSteps(flow.FlowType, page.Step); ok {
		page.Steps = steps
	}
	// One-page flows keep the stepped CSS shell but drop the stepper: a
	// single-node progress bar is noise, not orientation.
	if wfOnePageFlows[flow.FlowType] && len(page.Steps) <= 1 {
		page.Steps = nil
	}
}

func (a *App) wfPage(flow store.WebFlow) webFlowPage {
	link, label := a.channelReturnLink(flow.Channel)
	return webFlowPage{
		AppName: a.cfg.AppName, FlowType: flow.FlowType, Token: flow.Token, Step: flow.Step,
		BaseURL: a.cfg.BaseURL, WhatsAppLink: link, ReturnLabel: label,
		ReturnAppURL:      a.channelReturnAppLink(flow.Channel),
		ReturnFallbackURL: a.channelReturnFallback(flow.Channel),
	}
}

func (a *App) whatsappDeepLink() string {
	if a.cfg.WhatsAppPhoneNumber == "" {
		return ""
	}
	return "https://wa.me/" + strings.TrimPrefix(a.cfg.WhatsAppPhoneNumber, "+")
}

func channelDisplayLabel(channel string) string {
	switch strings.TrimSpace(strings.ToLower(channel)) {
	case service.ChannelWhatsApp:
		return "WhatsApp"
	case service.ChannelInstagram:
		return "Instagram"
	case service.ChannelFacebookMessenger:
		return "Facebook Messenger"
	case service.ChannelTikTok:
		return "TikTok"
	case service.ChannelTelegram:
		return "Telegram"
	case service.ChannelX:
		return "X"
	default:
		return "chat"
	}
}

func (a *App) channelReturnLink(channel string) (string, string) {
	label := channelDisplayLabel(channel)
	switch strings.TrimSpace(strings.ToLower(channel)) {
	case service.ChannelWhatsApp:
		return a.whatsappDeepLink(), label
	case service.ChannelInstagram:
		return "https://www.instagram.com/direct/inbox/", label
	case service.ChannelFacebookMessenger:
		if a.cfg.FacebookMessengerPageID != "" {
			return "https://m.me/" + a.cfg.FacebookMessengerPageID, label
		}
		return "https://www.messenger.com/", label
	case service.ChannelTikTok:
		return "https://www.tiktok.com/", label
	case service.ChannelTelegram:
		username := normalizeTelegramBotUsername(a.cfg.TelegramBotUsername)
		if username == "" {
			username = "TricoxsysBot"
		}
		return "https://t.me/" + username, label
	case service.ChannelX:
		return "https://x.com/messages", label
	default:
		return a.whatsappDeepLink(), "WhatsApp"
	}
}

func (a *App) channelReturnFallback(channel string) string {
	if strings.TrimSpace(strings.ToLower(channel)) != service.ChannelTelegram {
		return ""
	}
	username := normalizeTelegramBotUsername(a.cfg.TelegramBotUsername)
	if username == "" {
		username = "TricoxsysBot"
	}
	return "https://t.me/" + username
}

func (a *App) channelReturnAppLink(channel string) string {
	if strings.TrimSpace(strings.ToLower(channel)) != service.ChannelTelegram {
		return ""
	}
	username := normalizeTelegramBotUsername(a.cfg.TelegramBotUsername)
	if username == "" {
		username = "TricoxsysBot"
	}
	return "tg://resolve?domain=" + username
}

func normalizeTelegramBotUsername(username string) string {
	username = strings.TrimSpace(username)
	username = strings.TrimPrefix(username, "https://t.me/")
	username = strings.TrimPrefix(username, "http://t.me/")
	username = strings.TrimPrefix(username, "t.me/")
	username = strings.TrimPrefix(username, "@")
	username = strings.TrimRight(username, "/")
	for _, char := range username {
		if !((char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') ||
			char == '_') {
			return ""
		}
	}
	return username
}

// webFlowPage renders the current step of a web flow (GET).
func (a *App) webFlowPage(w http.ResponseWriter, r *http.Request) {
	flow, user, ok := a.webFlowContext(w, r)
	if !ok {
		return
	}
	if flow.Status == store.WebFlowExpired {
		page := a.wfPage(flow)
		page.Expired = true
		page.Title = "This link has expired"
		page.Intro = "Reopen the flow from your Faya chat to get a fresh link. Your details are safe and nothing was charged."
		a.renderStatus(w, "webflow.html", page, http.StatusGone)
		return
	}
	if flow.Status == store.WebFlowComplete {
		a.wfRenderDone(w, r, flow, a.wfPage(flow))
		return
	}
	page, err := a.wfRenderStep(r, flow, user)
	if err != nil {
		a.logger.WarnContext(r.Context(), "web flow render failed", "flow", flow.ID, "step", flow.Step, "error", err)
		http.Error(w, "Something went wrong loading this page. Go back to your chat and tap the link again.", http.StatusInternalServerError)
		return
	}
	a.wfPrefillMediaValues(&page, flow)
	a.wfDecorate(&page, flow)
	templateName := "webflow.html"
	if flow.FlowType == service.WebFlowUserProfile {
		templateName = "user_profile.html"
	}
	a.renderStatus(w, templateName, page, http.StatusOK)
}

// webFlowSubmit advances a web flow (POST). Step handlers either save
// progress and redirect back to GET (post/redirect/get), redirect onward to
// the hosted checkout, or complete the flow and render the done page.
func (a *App) webFlowSubmit(w http.ResponseWriter, r *http.Request) {
	flow, user, ok := a.webFlowContext(w, r)
	if !ok {
		return
	}
	if flow.Status != store.WebFlowOpen {
		http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
		return
	}
	// urlencoded posts take ParseForm; multipart posts (upload/voice fields
	// render as their own forms with enctype="multipart/form-data") take
	// ParseMultipartForm. On Go 1.21+ ParseMultipartForm returns
	// ErrNotMultipart for urlencoded bodies, so the branch matters.
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
	} else if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	action := strings.TrimSpace(r.FormValue("action"))
	if action == "cancel" {
		a.wfCancel(w, r, flow)
		return
	}
	page, err := a.wfHandleStep(w, r, flow, user, action)
	if err != nil {
		a.logger.WarnContext(r.Context(), "web flow step failed", "flow", flow.ID, "step", flow.Step, "error", err)
		http.Error(w, "Something went wrong saving that step. Go back and try again.", http.StatusInternalServerError)
		return
	}
	if page == nil {
		return // handler already redirected
	}
	a.wfPrefillMediaValues(page, flow)
	a.wfDecorate(page, flow)
	status := http.StatusOK
	if page.Error != "" {
		status = http.StatusUnprocessableEntity
	}
	a.renderStatus(w, "webflow.html", page, status)
}

// webFlowContext resolves the token into a flow and its owner.
func (a *App) webFlowContext(w http.ResponseWriter, r *http.Request) (store.WebFlow, store.User, bool) {
	token := chi.URLParam(r, "token")
	if len(token) < 32 {
		http.NotFound(w, r)
		return store.WebFlow{}, store.User{}, false
	}
	flow, err := a.store.WebFlowByToken(r.Context(), token)
	if err != nil {
		http.NotFound(w, r)
		return store.WebFlow{}, store.User{}, false
	}
	user, err := a.store.UserByID(r.Context(), flow.UserID)
	if err != nil {
		http.NotFound(w, r)
		return store.WebFlow{}, store.User{}, false
	}
	return flow, user, true
}

// wfPrefillMediaValues surfaces previously extracted upload/voice text as the
// field's value so a re-rendered step confirms what was read before asking the
// customer to continue. Any flow that adds an upload or voice field gets this
// automatically.
func (a *App) wfPrefillMediaValues(page *webFlowPage, flow store.WebFlow) {
	for i := range page.Fields {
		f := &page.Fields[i]
		if (f.Type == "upload" || f.Type == "voice") && f.Value == "" {
			f.Value = flow.Payload[f.Name]
		}
	}
}

// wfAdvance persists the new step/payload and redirects to the GET page
// (PRG), so a refresh never re-submits.
func (a *App) wfAdvance(w http.ResponseWriter, r *http.Request, flow store.WebFlow, nextStep string, payload map[string]string) {
	if err := a.store.SaveWebFlowProgress(r.Context(), flow.Token, nextStep, payload); err != nil {
		a.logger.WarnContext(r.Context(), "web flow save failed", "flow", flow.ID, "error", err)
		http.Error(w, "Could not save your progress. Go back and try again.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
}

// wfCancel abandons the flow without side effects: the flow is marked
// complete so the link stops working, and the session resets to the menu.
func (a *App) wfCancel(w http.ResponseWriter, r *http.Request, flow store.WebFlow) {
	if _, claimed, err := a.store.CompleteWebFlow(r.Context(), flow.Token); err == nil && claimed {
		// Wake the chat back to the menu without sending a message.
		if session, err := a.store.LoadSession(r.Context(), flow.UserID); err == nil && session.State == "web_flow_active" {
			session.State = "menu"
			session.Data = map[string]string{}
			_ = a.store.SaveSession(r.Context(), session)
		}
	}
	http.Redirect(w, r, "/w/"+flow.Token, http.StatusSeeOther)
}

// wfFinish claims the flow and sends the confirmation message (message 2).
// Only the claimer notifies, so this is safe to call from retried handlers
// and gateway callbacks alike. Done-page rendering follows in the caller.
// When targetChannel is provided, the message is sent to that channel.
func (a *App) wfFinish(ctx context.Context, flow store.WebFlow, message string, targetChannel ...string) error {
	return a.conversation.FinishWebFlow(ctx, flow, message, targetChannel...)
}

// wfRenderDone renders a completed flow's terminal page.
func (a *App) wfRenderDone(w http.ResponseWriter, r *http.Request, flow store.WebFlow, page webFlowPage) {
	page.Done = true
	page.FlowType = flow.FlowType
	page.Token = flow.Token
	page.AppName = a.cfg.AppName
	page.ReturnAppURL = a.channelReturnAppLink(flow.Channel)
	page.ReturnFallbackURL = a.channelReturnFallback(flow.Channel)
	if page.WhatsAppLink == "" {
		link, label := a.channelReturnLink(flow.Channel)
		page.WhatsAppLink = link
		if page.ReturnLabel == "" {
			page.ReturnLabel = label
		}
	} else if page.ReturnLabel == "" {
		page.ReturnLabel = channelDisplayLabel(flow.Channel)
	}
	if page.DoneTitle == "" {
		page.DoneTitle = "This request is closed"
		page.DoneBody = "Nothing was charged. Send MENU in chat to start again."
	}
	if page.DoneAction.Label == "" {
		if page.ReturnClose {
			page.DoneAction = webFlowAction{Kind: "close", Label: "Close browser"}
		} else {
			label := page.ReturnLabel
			if label == "" {
				label = "WhatsApp"
			}
			page.DoneAction = webFlowAction{Kind: "link", Label: "Back to " + label, URL: page.WhatsAppLink}
		}
	}
	a.renderStatus(w, "webflow.html", page, http.StatusOK)
}

// maybeCompleteWebFlowForPayment settles the open web flow that created the
// payment (identified by its payment_id column) after a gateway verification.
// It runs after VerifyAndApply so the customer gets message 2 without polling.
//
// Only a genuinely succeeded payment claims the flow and sends the
// confirmation; a cancelled, failed, abandoned, or still-pending attempt must
// never be reported as "Payment received". A superseded attempt — one that was
// abandoned at the gateway, the flow reopened for retry, and that then
// unexpectedly verifies succeeded — is auto-refunded instead, because the
// retry already moved the customer's money. Any other non-succeeded attempt
// reopens the flow at its review step (clearing the payment link) so the
// customer can pick a different payment method and retry — the caller can
// send them straight back into the flow. The guarded claim and the guarded
// reopen both make the webhook racing the return page harmless.
func (a *App) maybeCompleteWebFlowForPayment(ctx context.Context, payment store.PaymentView) string {
	if payment.Status == domain.StatusSucceeded {
		superseded, err := a.store.WebFlowAttemptSuperseded(ctx, payment.ID)
		if err != nil {
			a.logger.WarnContext(ctx, "web flow superseded check failed", "payment_id", payment.ID, "error", err)
			return ""
		}
		if superseded {
			a.autoRefundSupersededWebFlowAttempt(ctx, payment)
			return ""
		}
		flow, err := a.store.OpenWebFlowByPayment(ctx, payment.ID)
		if err != nil || flow.Status != store.WebFlowOpen {
			return ""
		}
		link := a.cfg.BaseURL + "/receipts/" + payment.ReceiptToken
		message := fmt.Sprintf("Payment received.\n\nMerchant: %s\nAmount: %s\n\nReceipt: %s\n\nOpen WhatsApp anytime and send MENU for more options.",
			payment.MerchantName, domain.FormatNGN(payment.AmountKobo), link)
		if err := a.wfFinish(ctx, flow, message); err != nil {
			a.logger.WarnContext(ctx, "web flow completion notify failed", "flow_id", flow.ID, "error", err)
		}
		return ""
	}
	return a.wfReopenForPaymentRetry(ctx, payment)
}

// wfReopenForPaymentRetry moves an open money flow that is parked on its
// gateway "checkout" step back to the "review" step (where the payment-method
// options render) when the gateway attempt did not succeed — the customer
// cancelled on the hosted Interswitch page, the card was declined, or the
// transaction was abandoned. Clearing the payment link means the abandoned
// attempt can no longer claim the flow, so retrying creates a fresh payment
// draft. Returns the reopened flow token, or "" when there was nothing to
// reopen (no open flow, a non-money flow, or a flow that already moved on).
//
// Design note — pending-then-success after reopen. Reopening clears the payment
// link *without* ever completing or aborting the abandoned payment and marks it
// superseded, so if the gateway later verifies the abandoned payment as
// succeeded (rare, but possible with slow providers or a customer who cancels
// then immediately succeeds on a different device), the success path in
// maybeCompleteWebFlowForPayment sees the superseded mark and auto-refunds it —
// the retry already moved the customer's money, and this late success must not
// charge twice. The refund is atomic and replay-safe, and exactly one message
// reports it; the abandoned attempt can never claim the reopened flow (its
// payment_id is cleared, and the success path only claims a flow still open on
// that exact payment id), so there is no double-notify and no double charge.
func (a *App) wfReopenForPaymentRetry(ctx context.Context, payment store.PaymentView) string {
	flow, err := a.store.OpenWebFlowByPayment(ctx, payment.ID)
	if err != nil || flow.Status != store.WebFlowOpen {
		return ""
	}
	switch flow.FlowType {
	case service.WebFlowPay, service.WebFlowPayInvoice, service.WebFlowThriftContribute,
		service.WebFlowData, service.WebFlowTopup, service.WebFlowIndividualPay:
	default:
		// Only money flows park on a gateway checkout step with a payment id.
		return ""
	}
	if flow.Step != "checkout" && flow.Step != "done" {
		return ""
	}
	payload := clonePayload(flow.Payload)
	delete(payload, "payment_id")
	delete(payload, "provider")
	if _, err := a.store.ReopenWebFlowForRetry(ctx, flow.Token, payment.ID, wfPaymentStepKey(flow.FlowType), payload); err != nil {
		a.logger.WarnContext(ctx, "web flow reopen for retry failed", "flow_id", flow.ID, "error", err)
		return ""
	}
	return flow.Token
}

// autoRefundSupersededWebFlowAttempt returns the customer's money for a
// web-flow attempt that was abandoned (the flow reopened for retry) and only
// later verified as succeeded — the retry already moved money, so this late
// success must never charge the customer twice. Store.RefundPayment is atomic
// and replay-safe (an already-refunded payment is skipped), so a webhook
// racing the return page can only produce one refund, and the customer gets
// exactly one message.
func (a *App) autoRefundSupersededWebFlowAttempt(ctx context.Context, payment store.PaymentView) {
	if _, err := a.store.RefundPayment(ctx, payment.ID, "auto-refund: superseded web-flow attempt", "auto", nil); err != nil {
		// A duplicate webhook/return-page hit after the first refund lands on a
		// payment that is already refunded — the refund is replay-safe, so this
		// is the expected quiet no-op, not a failure worth logging as error.
		if errors.Is(err, store.ErrPaymentNotSucceeded) {
			a.logger.InfoContext(ctx, "auto-refund superseded web-flow attempt already handled", "payment_id", payment.ID)
			return
		}
		a.logger.WarnContext(ctx, "auto-refund superseded web-flow attempt failed", "payment_id", payment.ID, "error", err)
		return
	}
	message := fmt.Sprintf("Payment received, then automatically refunded.\n\nMerchant: %s\nAmount: %s\n\nThe payment you retried was already completed, so this one was reversed automatically. No action needed.",
		payment.MerchantName, domain.FormatNGN(payment.AmountKobo))
	if err := a.conversation.NotifyWebFlowAutoRefund(ctx, payment.UserID, payment.Channel, message); err != nil {
		a.logger.WarnContext(ctx, "auto-refund notification failed", "payment_id", payment.ID, "error", err)
	}
}

// --- flow registry -------------------------------------------------------

// webFlowUser loads the user record without creating it.
func (a *App) webFlowUser(ctx context.Context, id uuid.UUID) (store.User, error) {
	return a.store.UserByID(ctx, id)
}

func wfMethodOptions(includeWallet bool) []webFlowOption {
	opts := []webFlowOption{
		{Value: service.ProviderInterswitch, Label: "Card checkout", Description: "Pay with a debit/credit card on the secure Interswitch page"},
		{Value: service.ProviderBankTransfer, Label: "Bank transfer", Description: "Complete a bank transfer on the Interswitch checkout"},
	}
	if includeWallet {
		opts = append(opts, webFlowOption{Value: service.ProviderWallet, Label: "Pay from wallet", Description: "Instant payment from your Faya wallet balance"})
	}
	return opts
}

// parseAmountKoboField converts a naira amount input to kobo.
func parseAmountKoboField(raw string) (int64, error) {
	amount, err := domain.ParseNGNAmount(strings.TrimSpace(raw), 1, 1<<62)
	if err != nil {
		return 0, err
	}
	return amount, nil
}

func wfInt(value string) int64 {
	n, _ := strconv.ParseInt(value, 10, 64)
	return n
}

// wfFieldError joins form errors into one page error message.
func wfFormError(messages []string) string {
	clean := make([]string, 0, len(messages))
	for _, m := range messages {
		if m != "" {
			clean = append(clean, m)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return strings.Join(clean, "\n")
}

var errWFGone = errors.New("web flow item no longer available")

func wfLinkText(baseURL, path string) string {
	return baseURL + path
}
