package app

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"whatsapp-payment-demo/internal/store"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *App) merchantStorefrontPage(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	sf, err := a.store.GetMerchantStorefront(r.Context(), merchantID)
	if err != nil {
		http.Error(w, "storefront unavailable", http.StatusInternalServerError)
		return
	}
	placement, _ := a.store.GetMerchantMarketplacePlacement(r.Context(), merchantID)
	a.renderMerchant(w, "merchant_storefront.html", r, "Storefront", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Storefront":       sf,
		"Placement":        placement,
		"Saved":            r.URL.Query().Get("saved") == "1",
	})
}

func (a *App) merchantStorefrontSave(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	sf := store.MerchantStorefront{
		MerchantID:   merchantID,
		DisplayName:  r.FormValue("display_name"),
		Category:     r.FormValue("category"),
		Description:  r.FormValue("description"),
		City:         r.FormValue("city"),
		WhatsApp:     r.FormValue("whatsapp"),
		WebsiteURL:   r.FormValue("website_url"),
		InstagramURL: r.FormValue("instagram_url"),
		XURL:         r.FormValue("x_url"),
		FacebookURL:  r.FormValue("facebook_url"),
		TikTokURL:    r.FormValue("tiktok_url"),
	}
	if strings.TrimSpace(sf.DisplayName) == "" {
		if m, err := a.store.MerchantByID(r.Context(), merchantID); err == nil {
			sf.DisplayName = m.Name
		}
	}
	if err := a.store.UpsertMerchantStorefront(r.Context(), sf); err != nil {
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/merchant/storefront?saved=1", http.StatusSeeOther)
}

func (a *App) merchantProductsPage(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	merchantID := merchantIDFromContext(r.Context())
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	products, err := a.store.ListMerchantProducts(r.Context(), merchantID, status)
	if err != nil {
		http.Error(w, "products unavailable", http.StatusInternalServerError)
		return
	}
	counts, _ := a.store.CountProductsByStatus(r.Context(), merchantID)
	a.renderMerchant(w, "merchant_products.html", r, "Products", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Products":         products,
		"StatusFilter":     status,
		"Counts":           counts,
	})
}

func (a *App) merchantProductNewPage(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	a.renderMerchant(w, "merchant_product_edit.html", r, "Add product", map[string]any{
		"Product":          store.MerchantProduct{Currency: "NGN", Availability: "in_stock", Status: "draft"},
		"IsNew":            true,
		"PriceDisplay":     "",
		"StockQtyDisplay":  "",
	})
}

func parsePriceKobo(v string) int64 {
	v = strings.TrimSpace(strings.ReplaceAll(v, ",", ""))
	if v == "" { return 0 }
	// Accept naira like 7500 or 7500.00
	if strings.Contains(v, ".") {
		parts := strings.SplitN(v, ".", 2)
		naira, _ := strconv.ParseInt(parts[0], 10, 64)
		koboStr := parts[1]
		if len(koboStr) == 1 { koboStr += "0" }
		if len(koboStr) > 2 { koboStr = koboStr[:2] }
		kobo, _ := strconv.ParseInt(koboStr, 10, 64)
		if naira < 0 { return naira*100 - kobo }
		return naira*100 + kobo
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n * 100
}

func parseOptionalInt(v string) *int {
	v = strings.TrimSpace(v)
	if v == "" { return nil }
	n, err := strconv.Atoi(v)
	if err != nil { return nil }
	return &n
}

func (a *App) merchantProductCreate(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" {
		http.Error(w, "forbidden", http.StatusForbidden); return
	}
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden); return
	}
	if err := r.ParseForm(); err != nil { http.Error(w, "invalid form", http.StatusBadRequest); return }
	merchantID := merchantIDFromContext(r.Context())
	p := store.MerchantProduct{
		MerchantID:   merchantID,
		Name:         r.FormValue("name"),
		Description:  r.FormValue("description"),
		Category:     r.FormValue("category"),
		PriceKobo:    parsePriceKobo(r.FormValue("price")),
		Currency:     "NGN",
		Availability: r.FormValue("availability"),
		StockQty:     parseOptionalInt(r.FormValue("stock_qty")),
		ImageURL:     r.FormValue("image_url"),
	}
	if strings.TrimSpace(p.Name) == "" || p.PriceKobo <= 0 {
		http.Error(w, "name and valid price are required", http.StatusBadRequest); return
	}
	id, err := a.store.CreateMerchantProduct(r.Context(), p)
	if err != nil { http.Error(w, "create failed", http.StatusInternalServerError); return }
	// optional submit on create
	if r.FormValue("action") == "submit" {
		_ = a.store.SubmitMerchantProductForApproval(r.Context(), merchantID, id, merchantMemberEmailFromContext(r.Context()))
	}
	http.Redirect(w, r, "/merchant/products/"+id.String(), http.StatusSeeOther)
}

func (a *App) merchantProductEditPage(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" { http.Error(w, "forbidden", http.StatusForbidden); return }
	merchantID := merchantIDFromContext(r.Context())
	productID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	p, err := a.store.GetMerchantProduct(r.Context(), merchantID, productID)
	if err != nil { http.NotFound(w, r); return }
	events, _ := a.store.ListMerchantProductEvents(r.Context(), productID, 10)
	priceDisplay := ""
	if p.PriceKobo > 0 {
		if p.PriceKobo%100 == 0 { priceDisplay = strconv.FormatInt(p.PriceKobo/100, 10) } else { priceDisplay = strconv.FormatInt(p.PriceKobo/100, 10) + "." + fmt.Sprintf("%02d", p.PriceKobo%100) }
	}
	stockQtyDisplay := ""
	if p.StockQty != nil { stockQtyDisplay = strconv.Itoa(*p.StockQty) }
	a.renderMerchant(w, "merchant_product_edit.html", r, "Edit product", map[string]any{
		"Product": p, "IsNew": false, "Events": events, "PriceDisplay": priceDisplay, "StockQtyDisplay": stockQtyDisplay,
	})
}

func (a *App) merchantProductUpdate(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" { http.Error(w, "forbidden", http.StatusForbidden); return }
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) { http.Error(w, "invalid CSRF token", http.StatusForbidden); return }
	if err := r.ParseForm(); err != nil { http.Error(w, "invalid form", http.StatusBadRequest); return }
	merchantID := merchantIDFromContext(r.Context())
	productID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	p := store.MerchantProduct{
		ID: productID, MerchantID: merchantID,
		Name: r.FormValue("name"), Description: r.FormValue("description"), Category: r.FormValue("category"),
		PriceKobo: parsePriceKobo(r.FormValue("price")), Currency: "NGN", Availability: r.FormValue("availability"),
		StockQty: parseOptionalInt(r.FormValue("stock_qty")), ImageURL: r.FormValue("image_url"),
	}
	if strings.TrimSpace(p.Name) == "" || p.PriceKobo <= 0 { http.Error(w, "name and valid price are required", http.StatusBadRequest); return }
	if err := a.store.UpdateMerchantProduct(r.Context(), p); err != nil { http.Error(w, "update failed", http.StatusInternalServerError); return }
	if r.FormValue("action") == "submit" {
		_ = a.store.SubmitMerchantProductForApproval(r.Context(), merchantID, productID, merchantMemberEmailFromContext(r.Context()))
	}
	http.Redirect(w, r, "/merchant/products/"+productID.String(), http.StatusSeeOther)
}

func (a *App) merchantProductSubmit(w http.ResponseWriter, r *http.Request) {
	if merchantRoleFromContext(r.Context()) != "owner" { http.Error(w, "forbidden", http.StatusForbidden); return }
	if r.FormValue("csrf_token") != merchantCSRFFromContext(r.Context()) { http.Error(w, "invalid CSRF token", http.StatusForbidden); return }
	merchantID := merchantIDFromContext(r.Context())
	productID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	if err := a.store.SubmitMerchantProductForApproval(r.Context(), merchantID, productID, merchantMemberEmailFromContext(r.Context())); err != nil {
		http.Error(w, "submit failed: "+err.Error(), http.StatusBadRequest); return
	}
	http.Redirect(w, r, "/merchant/products/"+productID.String(), http.StatusSeeOther)
}

func (a *App) adminMarketplaceProducts(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "" { status = "pending_approval" }
	queryStatus := status
	if status == "all" { queryStatus = "" }
	products, err := a.store.ListProductsForApproval(r.Context(), queryStatus, 200)
	if err != nil { http.Error(w, "products unavailable", http.StatusInternalServerError); return }
	// counts
	pending, _ := a.store.ListProductsForApproval(r.Context(), "pending_approval", 1000)
	approved, _ := a.store.ListProductsForApproval(r.Context(), "approved", 1000)
	a.renderAdmin(w, "admin_marketplace_products.html", r, "Product approvals", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Products":         products,
		"StatusFilter":     status,
		"PendingCount":     len(pending),
		"ApprovedCount":    len(approved),
	})
}

func (a *App) adminMarketplaceProductReview(w http.ResponseWriter, r *http.Request) {
	productID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	p, err := a.store.GetMerchantProductByID(r.Context(), productID)
	if err != nil { http.NotFound(w, r); return }
	merchant, err := a.store.MerchantByID(r.Context(), p.MerchantID)
	if err != nil { http.Error(w, "merchant unavailable", http.StatusInternalServerError); return }
	events, _ := a.store.ListMerchantProductEvents(r.Context(), productID, 20)
	placement, _ := a.store.GetMerchantMarketplacePlacement(r.Context(), p.MerchantID)
	storefront, _ := a.store.GetMerchantStorefront(r.Context(), p.MerchantID)
	a.renderAdmin(w, "admin_marketplace_product_review.html", r, "Product review", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Product":          p,
		"Merchant":         merchant,
		"Events":           events,
		"Placement":        placement,
		"Storefront":       storefront,
		"Error":            r.URL.Query().Get("error"),
	})
}

func (a *App) adminMarketplaceProductReviewPost(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != csrfFromContext(r.Context()) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden); return
	}
	productID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	decision := r.FormValue("decision")
	reason := r.FormValue("reason")
	actorID := adminIDFromContext(r.Context())
	actorEmail := adminEmailFromContext(r.Context())
	if err := a.store.ReviewMerchantProduct(r.Context(), productID, decision, reason, actorID, actorEmail); err != nil {
		http.Redirect(w, r, "/admin/marketplace/products/"+productID.String()+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	a.audit(r, "admin.marketplace.product_review", "merchant_product", productID.String(), map[string]any{"decision": decision, "reason": reason})
	http.Redirect(w, r, "/admin/marketplace/products/"+productID.String(), http.StatusSeeOther)
}

func (a *App) adminMarketplaceMerchants(w http.ResponseWriter, r *http.Request) {
	rows, err := a.store.ListMerchantMarketplacePlacements(r.Context())
	if err != nil { http.Error(w, "marketplace unavailable", http.StatusInternalServerError); return }
	selectedID, _ := uuid.Parse(r.URL.Query().Get("merchant"))
	var selected *store.MerchantMarketplaceRow
	var events []store.MerchantMarketplacePlacementEvent
	if selectedID != uuid.Nil {
		for i := range rows {
			if rows[i].MerchantID == selectedID { selected = &rows[i]; break }
		}
		events, _ = a.store.ListMarketplacePlacementEvents(r.Context(), selectedID, 20)
	} else if len(rows) > 0 {
		selected = &rows[0]
		events, _ = a.store.ListMarketplacePlacementEvents(r.Context(), rows[0].MerchantID, 20)
	}
	a.renderAdmin(w, "admin_marketplace_merchants.html", r, "Marketplace placement", map[string]any{
		"GeneratedAtLabel": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Rows":             rows,
		"Selected":         selected,
		"Events":           events,
		"Saved":            r.URL.Query().Get("saved") == "1",
		"Error":            r.URL.Query().Get("error"),
	})
}

func (a *App) adminMarketplaceMerchantPlacement(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("csrf_token") != csrfFromContext(r.Context()) { http.Error(w, "invalid CSRF token", http.StatusForbidden); return }
	merchantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	status := r.FormValue("status")
	rank, _ := strconv.Atoi(r.FormValue("featured_rank"))
	section := r.FormValue("featured_section")
	badge := r.FormValue("badge")
	reason := r.FormValue("reason")
	actorID := adminIDFromContext(r.Context())
	actorEmail := adminEmailFromContext(r.Context())
	if err := a.store.UpsertMerchantMarketplacePlacement(r.Context(), merchantID, status, rank, section, badge, reason, actorID, actorEmail); err != nil {
		http.Redirect(w, r, "/admin/marketplace/merchants?merchant="+merchantID.String()+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	a.audit(r, "admin.marketplace.placement", "merchant", merchantID.String(), map[string]any{"status": status, "reason": reason, "featured_rank": rank})
	http.Redirect(w, r, "/admin/marketplace/merchants?merchant="+merchantID.String()+"&saved=1", http.StatusSeeOther)
}

func (a *App) marketplaceHome(w http.ResponseWriter, r *http.Request) {
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	merchants, err := a.store.ListPublicMarketplaceMerchants(r.Context(), category, q, 60)
	if err != nil {
		a.logger.WarnContext(r.Context(), "marketplace home", "error", err)
		http.Error(w, "marketplace unavailable", http.StatusInternalServerError)
		return
	}
	// collect categories for filter
	catSet := map[string]struct{}{}
	for _, m := range merchants {
		c := strings.TrimSpace(m.Category)
		if c != "" { catSet[c] = struct{}{} }
	}
	cats := make([]string, 0, len(catSet))
	for c := range catSet { cats = append(cats, c) }
	sortStrings(cats)
	featured := make([]store.MerchantMarketplaceRow, 0)
	listed := make([]store.MerchantMarketplaceRow, 0, len(merchants))
	for _, m := range merchants {
		if m.PlacementStatus == "featured" { featured = append(featured, m) } else { listed = append(listed, m) }
	}
	a.render(w, "marketplace_home.html", map[string]any{
		"Title": "Marketplace", "AppName": a.cfg.AppName,
		"Merchants": merchants, "Featured": featured, "Listed": listed,
		"Categories": cats, "Category": category, "Query": q,
		"Year": time.Now().UTC().Year(),
	})
}

func (a *App) marketplaceMerchant(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	merchant, sf, placement, err := a.store.GetPublicMerchantStorefront(r.Context(), id)
	if err != nil { http.NotFound(w, r); return }
	products, _ := a.store.ListPublicMerchantProducts(r.Context(), id)
	name := strings.TrimSpace(sf.DisplayName)
	if name == "" { name = merchant.Name }
	a.render(w, "marketplace_merchant.html", map[string]any{
		"Title": name, "AppName": a.cfg.AppName,
		"Merchant": merchant, "Storefront": sf, "Placement": placement,
		"Products": products, "DisplayName": name,
		"Year": time.Now().UTC().Year(),
	})
}

func (a *App) marketplaceProduct(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil { http.NotFound(w, r); return }
	detail, err := a.store.GetPublicProduct(r.Context(), id)
	if err != nil { http.NotFound(w, r); return }
	name := strings.TrimSpace(detail.Storefront.DisplayName)
	if name == "" { name = detail.Merchant.Name }
	// also fetch other products for "more from merchant"
	others, _ := a.store.ListPublicMerchantProducts(r.Context(), detail.Merchant.ID)
	more := make([]store.MerchantProduct, 0, len(others))
	for _, p := range others {
		if p.ID != detail.Product.ID { more = append(more, p) }
		if len(more) >= 4 { break }
	}
	a.render(w, "marketplace_product.html", map[string]any{
		"Title": detail.Product.Name, "AppName": a.cfg.AppName,
		"Product": detail.Product, "Merchant": detail.Merchant,
		"Storefront": detail.Storefront, "Placement": detail.Placement,
		"MerchantName": name, "MoreProducts": more,
		"Year": time.Now().UTC().Year(),
	})
}

func sortStrings(s []string) {
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
}
