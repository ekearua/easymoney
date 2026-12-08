package app

import (
	"net/http"

	"whatsapp-payment-demo/internal/service"
	"whatsapp-payment-demo/internal/store"
)

func (a *App) wfMerchantHubStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	page.Title = "Merchant tools"
	page.Intro = "Choose a merchant action. This page is a shortcut hub; each action opens the right form."
	page.Review = []webFlowLine{
		{Term: "Register business", Desc: "Submit your business for review and activation."},
		{Term: "Create invoice", Desc: "Generate an invoice and share a payment link."},
		{Term: "Dashboard", Desc: "View merchant dashboard in chat."},
		{Term: "KYB status / upgrade", Desc: "Check status or request a higher business tier."},
	}
	page.Actions = []webFlowAction{
		{Kind: "link", Label: "Register business", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowMerchantRegister, nil)},
		{Kind: "link", Label: "Create invoice", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowInvoiceCreate, nil)},
		{Kind: "link", Label: "Request KYB upgrade", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowKYBRequest, nil)},
	}
	page.Done = false
	_ = user
	return page, nil
}

func (a *App) wfThriftHubStep(r *http.Request, flow store.WebFlow, user store.User) (webFlowPage, error) {
	page := a.wfPage(flow)
	page.Title = "Thrift"
	page.Intro = "Choose a thrift action. This page is a shortcut hub; each action opens the right form."
	page.Review = []webFlowLine{
		{Term: "Become individual", Desc: "Required before creating or managing thrift groups."},
		{Term: "Create group", Desc: "Set up a thrift contribution group."},
		{Term: "Join group", Desc: "Join an existing group by name/code."},
		{Term: "My groups", Desc: "Open your thrift groups in chat dashboard."},
	}
	page.Actions = []webFlowAction{
		{Kind: "link", Label: "Become individual", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowIndividualUpgrade, nil)},
		{Kind: "link", Label: "Create group", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowThriftCreate, nil)},
		{Kind: "link", Label: "Join group", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowThriftJoin, nil)},
		{Kind: "link", Label: "Pay contribution", URL: a.wfHubFlowURL(r, user, flow.Channel, service.WebFlowThriftContribute, nil)},
	}
	_ = user
	return page, nil
}

func (a *App) wfHubFlowURL(r *http.Request, user store.User, channel, flowType string, payload map[string]string) string {
	if payload == nil {
		payload = map[string]string{}
	}
	if flow, found, err := a.store.OpenWebFlowForUser(r.Context(), user.ID, flowType); err == nil && found {
		_ = a.store.SaveWebFlowProgress(r.Context(), flow.Token, "", payload)
		return a.cfg.BaseURL + "/w/" + flow.Token
	}
	flow, err := a.store.MintWebFlow(r.Context(), user.ID, channel, flowType, payload, "", a.cfg.SessionTTL)
	if err != nil {
		return a.cfg.BaseURL
	}
	return a.cfg.BaseURL + "/w/" + flow.Token
}
