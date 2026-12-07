package app

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"whatsapp-payment-demo/internal/store"
	"whatsapp-payment-demo/web"
)

func TestMetricsSystemAttention(t *testing.T) {
	t.Parallel()
	healthy := metricsSystemAttention(BackupPanel{}, true, SyntheticPanel{HasRun: true, LastOK: true}, true, true)
	if healthy != "" {
		t.Fatalf("healthy systems must not raise attention, got %q", healthy)
	}

	attention := metricsSystemAttention(
		BackupPanel{AnyStale: true, ArchiverFailing: true}, true,
		SyntheticPanel{HasRun: true, LastOK: false, OutboxStale: true}, true, true,
	)
	want := "backup heartbeat stale · WAL archiver failing · synthetic check failed · outbox backlog stale"
	if attention != want {
		t.Fatalf("attention = %q, want %q", attention, want)
	}

	unavailable := metricsSystemAttention(BackupPanel{AnyStale: true}, false, SyntheticPanel{HasRun: true, LastOK: false, OutboxStale: true}, false, false)
	if unavailable != "" {
		t.Fatalf("unavailable data must not be presented as a health incident, got %q", unavailable)
	}
}

func TestMetricsTemplateStage1(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName":          "Faya",
		"Title":            "Metrics",
		"CSRF":             "x",
		"AdminRole":        "admin",
		"Path":             "/admin/metrics",
		"GeneratedAtLabel": "30 Nov 2026 12:00 UTC",
		"Metrics": store.Metrics{
			Users: 12, Payments: 20, Succeeded: 15, Failed: 2, Pending: 3,
			VolumeKobo: 250000, WebhookFailures: 1, DataOrders: 8,
			DataFulfilled: 6, DataFailures: 2, SMSRequests: 4, SuccessRate: 75,
		},
		"SyntheticPanel": SyntheticPanel{HasRun: true, LastOK: true, OutboxPending: 2, Outbox: "2 queued"},
	}
	if err := tmpl.ExecuteTemplate(buf, "metrics.html", data); err != nil {
		t.Fatalf("execute metrics.html: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`/static/brand/faya-mark.svg`,
		`aria-current="page"`,
		`hx-boost="true"`,
		`hx-target="main"`,
		`hx-swap="outerHTML"`,
		`hx-history-elt`,
		`data-admin-page-class="admin-main admin-metrics"`,
		`data-sidebar-section="overview"`,
		`data-admin-announcer`,
		`admin-kpi-band`,
		"Operational queues",
		"Payment exceptions",
		"Delivery recovery",
		"Data fulfilment",
		"Review queues",
		`href="/admin/webhooks"`,
		`href="/admin/dead-letter"`,
		`href="/admin/reconciliation"`,
		"All time",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered dashboard missing %q", want)
		}
	}
	for _, rejected := range []string{"Add customer", "Negotiation", "Deal Closed", "Search customer"} {
		if strings.Contains(out, rejected) {
			t.Errorf("CRM reference artifact leaked into dashboard: %q", rejected)
		}
	}
}

func TestMetricsTemplateRoleAwareQueues(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName": "Faya", "Title": "Metrics", "CSRF": "x",
		"AdminRole": "support", "Path": "/admin/metrics",
		"Metrics": store.Metrics{},
	}
	if err := tmpl.ExecuteTemplate(buf, "metrics.html", data); err != nil {
		t.Fatalf("execute support metrics.html: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Account &amp; access") {
		t.Error("support role should receive the account/access lane")
	}
	for _, forbidden := range []string{"Review queues", `href="/admin/webhooks"`, `href="/admin/dead-letter"`, `href="/admin/fraud"`} {
		if strings.Contains(out, forbidden) {
			t.Errorf("support dashboard exposed restricted queue %q", forbidden)
		}
	}
}

func TestMetricsTemplateUnavailableStates(t *testing.T) {
	t.Parallel()
	tmpl := parseTOTPTestTemplates(t)
	buf := new(strings.Builder)
	data := map[string]any{
		"AppName": "Faya", "Title": "Metrics", "CSRF": "x",
		"AdminRole":            "admin",
		"Path":                 "/admin/metrics",
		"MetricsUnavailable":   true,
		"AIUnavailable":        true,
		"TrustUnavailable":     true,
		"BackupUnavailable":    true,
		"SyntheticUnavailable": true,
		"OutboxUnavailable":    true,
		"ReentryUnavailable":   true,
	}
	if err := tmpl.ExecuteTemplate(buf, "metrics.html", data); err != nil {
		t.Fatalf("execute unavailable metrics.html: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Some data is unavailable",
		"This is not the same as “never run”",
		"This is not the same as “no run recorded”",
		"No empty-funnel conclusion",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("unavailable dashboard missing %q", want)
		}
	}
}

func TestAdminMainFragment(t *testing.T) {
	t.Parallel()
	page := `<html><body><aside>nav</aside><main class="admin-main"><h1>Metrics</h1><p>body</p></main></body></html>`
	want := `<main class="admin-main"><h1>Metrics</h1><p>body</p></main>`
	if got := adminMainFragment(page); got != want {
		t.Fatalf("fragment = %q, want %q", got, want)
	}
	if got := adminMainFragment("<html><body>no main</body></html>"); got != "<html><body>no main</body></html>" {
		t.Fatalf("a page without main must not be emptied, got %q", got)
	}
}

func TestRenderAdminHtmxFragment(t *testing.T) {
	t.Parallel()
	app := &App{
		templates: parseTOTPTestTemplates(t),
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	r := httptest.NewRequest("GET", "/admin/metrics", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	app.renderAdmin(w, "metrics.html", r, "Metrics", map[string]any{
		"Metrics":   store.Metrics{},
		"AdminRole": "admin",
		"Path":      "/admin/metrics",
		"CSRF":      "x",
	})
	out := w.Body.String()
	if strings.Contains(out, "<html") || strings.Contains(out, "<aside") {
		t.Errorf("htmx response must contain only the main region, got %q", out)
	}
	if !strings.Contains(out, "Operational metrics") {
		t.Error("htmx response is missing the page content")
	}
}

func TestAdminTemplatesCloseLayoutWrapper(t *testing.T) {
	t.Parallel()
	entries, err := web.Assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	closes := regexp.MustCompile(`</main>\s*</div>\s*</body>`)
	historyElt := regexp.MustCompile(`<main[^>]*hx-history-elt`)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".html") {
			continue
		}
		src, err := web.Assets.ReadFile("templates/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), `{{template "nav"`) {
			continue
		}
		if !closes.Match(src) {
			t.Errorf("%s includes the admin navigation but never closes its layout wrapper", entry.Name())
		}
		if !historyElt.Match(src) {
			t.Errorf("%s lets htmx cache the whole body, which would replace the sidebar on Back; mark its <main> hx-history-elt", entry.Name())
		}
		if !strings.Contains(string(src), `rel="preload" href="/static/fonts/Montserrat-Variable.ttf"`) {
			t.Errorf("%s does not preload Montserrat, so the first paint flashes a fallback face", entry.Name())
		}
	}
}

func TestStaticAssetsRevalidateWithETag(t *testing.T) {
	t.Parallel()
	handler := staticAssets(web.Assets)

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/static/styles.css", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("static stylesheet status = %d, want 200", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("static stylesheet has no ETag, so browsers must re-download it on every reload")
	}
	if got := first.Header().Get("Cache-Control"); got != "public, max-age=0, must-revalidate" {
		t.Fatalf("Cache-Control = %q, want revalidating cache", got)
	}

	req := httptest.NewRequest(http.MethodGet, "/static/styles.css", nil)
	req.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, req)
	if second.Code != http.StatusNotModified {
		t.Fatalf("revalidated stylesheet status = %d, want 304", second.Code)
	}
	if second.Body.Len() != 0 {
		t.Fatalf("304 response must not carry a body, got %d bytes", second.Body.Len())
	}
}

func TestAdminStage1AssetsEmbedded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"static/brand/faya-mark.svg",
		"static/fonts/Montserrat-Variable.ttf",
		"static/admin.js",
	} {
		if _, err := web.Assets.ReadFile(name); err != nil {
			t.Errorf("required admin asset %q is not embedded: %v", name, err)
		}
	}
}
